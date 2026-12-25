package commands

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
)

// owner_broadcast.go gives the panel the same broadcast .bc sends: one quota,
// one send loop, one history.

const broadcastRecordBound = 10 * time.Second

// broadcastRun is the history of one batch. A history that cannot be written
// never stops the batch.
type broadcastRun struct {
	st     *broadcastState
	deps   *Deps
	id     string
	stop   context.Context
	cancel context.CancelFunc
}

func (st *broadcastState) startRun(ctx context.Context, deps *Deps, origin string, sess broadcastSession) *broadcastRun {
	r := &broadcastRun{st: st, deps: deps, id: cmp.Or(sess.runID, newRunID())}
	r.stop, r.cancel = context.WithCancel(ctx)
	st.mu.Lock()
	st.runs[r.id] = r.cancel
	st.mu.Unlock()
	mode, kind := "chat", sess.draft.mediaKind
	if sess.mode == broadcastModeSWGC {
		mode = "status"
	}
	if kind == "" {
		kind = "text"
	}
	targets := make([]store.BroadcastTarget, 0, len(sess.targets))
	for _, t := range sess.targets {
		targets = append(targets, store.BroadcastTarget{JID: t.JID, Subject: t.Subject})
	}
	r.record(ctx, func(ctx context.Context, db *store.DB) error {
		return db.CreateBroadcastRun(ctx, store.BroadcastRun{ID: r.id, Origin: origin, Mode: mode, Kind: kind}, targets)
	})
	return r
}

func (r *broadcastRun) record(ctx context.Context, write func(context.Context, *store.DB) error) {
	if r.deps == nil || r.deps.DB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), broadcastRecordBound)
	defer cancel()
	if err := write(ctx, r.deps.DB); err != nil {
		slog.Warn("broadcast_history_failed", "err", err)
	}
	if r.deps.OnBroadcast != nil {
		r.deps.OnBroadcast(r.id)
	}
}

func (r *broadcastRun) mark(ctx context.Context, t broadcastTarget, status string) {
	r.record(ctx, func(ctx context.Context, db *store.DB) error { return db.SetBroadcastTarget(ctx, r.id, t.JID, status) })
}

func (r *broadcastRun) finish(ctx context.Context, short bool) {
	r.cancel()
	r.st.mu.Lock()
	delete(r.st.runs, r.id)
	r.st.mu.Unlock()
	status := store.BroadcastDone
	if short {
		status = store.BroadcastStopped
	}
	r.record(ctx, func(ctx context.Context, db *store.DB) error { return db.FinishBroadcastRun(ctx, r.id, status) })
}

// broadcastOutcome names a send's result. Only an error that proves WhatsApp
// did not take the message counts as failed; the rest may have arrived.
func broadcastOutcome(err error) string {
	switch {
	case err == nil:
		return store.TargetSent
	case errors.Is(err, ErrBroadcastRetryable), errors.Is(err, whatsmeow.ErrNotConnected), errors.Is(err, whatsmeow.ErrServerReturnedError):
		return store.TargetFailed
	}
	return store.TargetUnknown
}

// Broadcast is a checked message with its targets, ready to send.
type Broadcast struct {
	deps  *Deps
	reply dispatch.ReplyMessenger
	sess  broadcastSession
	// Skipped counts targets the bot has left, when the request allows that.
	Skipped int
}

// BroadcastRequest is what the owner filled in. Media is a JPEG, PNG or MP4.
type BroadcastRequest struct {
	// SkipGone leaves out groups the bot is no longer in instead of refusing.
	SkipGone bool
	Status   bool
	Text     string
	Media    []byte
	Mime     string
	Targets  []string
}

// BroadcastQuota is the hourly window .bc and the panel share.
func (dp *Deps) BroadcastQuota() (used, limit int) {
	if dp.broadcasts == nil {
		return 0, broadcastRateCap
	}
	used, _ = dp.broadcasts.usage(dp.broadcasts.clock())
	return used, broadcastRateCap
}

// PlanBroadcast checks a message and its targets without sending anything.
func (dp *Deps) PlanBroadcast(ctx context.Context, req BroadcastRequest) (*Broadcast, error) {
	reply, ok := dp.Media.(dispatch.ReplyMessenger)
	if !ok || dp.GroupLister == nil || dp.broadcasts == nil {
		return nil, whatsmeow.ErrNotConnected
	}
	b := &Broadcast{deps: dp, reply: reply}
	text := mention.Passive(cleanBroadcastText(req.Text), nil)
	if len(req.Media) == 0 {
		if text == "" {
			return nil, &SettingError{Text: "Tulis isi siarannya dulu."}
		}
		if len(text) > broadcastMaxDraftBytes {
			return nil, &SettingError{Text: fmt.Sprintf("Teksnya terlalu panjang, paling panjang %d huruf.", broadcastMaxDraftBytes)}
		}
		b.sess.draft = broadcastDraft{kind: broadcastDraftText, text: text}
	} else {
		kind, isMedia := map[string]string{"image/jpeg": "image", "image/png": "image", "video/mp4": "video"}[req.Mime]
		if !isMedia {
			return nil, &SettingError{Text: "Pilih gambar JPG atau PNG, atau video MP4."}
		}
		if len(text) > broadcastMaxCaptionBytes {
			return nil, &SettingError{Text: fmt.Sprintf("Keterangan media paling panjang %d huruf.", broadcastMaxCaptionBytes)}
		}
		if req.Status {
			if err := groupStatusMediaGuard(kind, req.Media, 0); err != nil {
				return nil, &SettingError{Text: "Media itu terlalu besar untuk status grup, atau videonya lebih dari 90 detik."}
			}
		}
		b.sess.draft = broadcastDraft{kind: broadcastDraftMedia, caption: text, mediaKind: kind, mimeType: req.Mime}
		b.sess.mediaData, b.sess.mediaMime = req.Media, req.Mime
	}
	if req.Status {
		if _, ok := groupStatusSender(dp); !ok {
			return nil, whatsmeow.ErrNotConnected
		}
		b.sess.mode = broadcastModeSWGC
	}
	groups, err := dp.GroupLister.ListGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("broadcast: list groups: %w", err)
	}
	joined := map[string]string{}
	for _, g := range groups {
		joined[strings.TrimSpace(g.JID)] = strings.TrimSpace(g.Subject)
	}
	for _, jid := range req.Targets {
		subject, ok := joined[jid]
		if !ok && req.SkipGone {
			b.Skipped++
			continue
		}
		if !ok || !isBroadcastGroupJID(jid) {
			return nil, &SettingError{Text: "Salah satu grup sudah tidak diikuti bot. Pilih ulang tujuannya."}
		}
		if !slices.ContainsFunc(b.sess.targets, func(t broadcastTarget) bool { return t.JID == jid }) {
			b.sess.targets = append(b.sess.targets, broadcastTarget{JID: jid, Subject: subject})
		}
	}
	return b, nil
}

// Targets counts the groups that will get it.
func (b *Broadcast) Targets() int { return len(b.sess.targets) }

// Large says the send needs a stronger confirmation.
func (b *Broadcast) Large() bool { return len(b.sess.targets) > broadcastLargeConfirm }

// Estimate is the expected duration at the normal pace.
func (b *Broadcast) Estimate() time.Duration {
	return time.Duration(len(b.sess.targets)) * (broadcastDelayMin + broadcastDelayMax) / 2
}

// upload turns the picture or video into one leaf every chat gets.
func (b *Broadcast) upload(ctx context.Context) error {
	if b.sess.draft.kind != broadcastDraftMedia || b.sess.draft.leaf != nil {
		return nil
	}
	if b.deps.PrepareMedia == nil {
		return whatsmeow.ErrNotConnected
	}
	leaf, err := b.deps.PrepareMedia(ctx, b.sess.draft.mediaKind, b.sess.mediaMime, "", b.sess.mediaData)
	if err != nil {
		return fmt.Errorf("broadcast: upload: %w", err)
	}
	b.sess.draft.leaf, b.sess.draft.media = leaf, ingest.MediaInfoOf(leaf)
	return nil
}

// Preview sends the message to one private chat, outside the group quota. A
// status arrives there as a normal message.
func (b *Broadcast) Preview(ctx context.Context, jid string) error {
	if err := b.upload(ctx); err != nil {
		return err
	}
	sess := b.sess
	sess.mode = broadcastModeChat
	return b.deps.broadcasts.sendOne(ctx, b.reply, b.deps, sess, broadcastTarget{JID: jid})
}

// Prepare checks the quota and uploads what every chat will get. It returns
// the id the history lists the batch under.
func (b *Broadcast) Prepare(ctx context.Context) (string, error) {
	st := b.deps.broadcasts
	switch {
	case len(b.sess.targets) == 0:
		return "", &SettingError{Text: "Pilih grup tujuannya dulu."}
	case !st.canTake(st.clock(), len(b.sess.targets)):
		_, left := st.usage(st.clock())
		return "", &SettingError{Text: fmt.Sprintf("Sisa kuota jam ini %d grup. Kurangi tujuannya atau tunggu.", left)}
	}
	if b.sess.mode == broadcastModeChat {
		if err := b.upload(ctx); err != nil {
			return "", err
		}
		b.sess.mediaData = nil // every chat gets the uploaded copy
	}
	b.sess.runID = newRunID()
	return b.sess.runID, nil
}

// Send delivers a prepared broadcast and returns when the last group is done.
func (b *Broadcast) Send(ctx context.Context) error {
	if len(b.sess.mediaData) > 0 {
		held, release, err := media.AcquirePayload(ctx)
		if err != nil {
			return fmt.Errorf("broadcast: media slot: %w", err)
		}
		defer release()
		ctx = held
	}
	_, err := b.deps.broadcasts.deliver(ctx, b.reply, b.deps, store.OriginPanel, b.sess, func(broadcastTarget, error) {})
	if errors.Is(err, context.Canceled) {
		return nil // stopped on purpose; the history says so
	}
	return err
}

func newRunID() string { return strings.ToLower(rand.Text()) }

// BroadcastRunning reports the batches being sent now.
func (dp *Deps) BroadcastRunning() []string {
	if dp.broadcasts == nil {
		return nil
	}
	dp.broadcasts.mu.Lock()
	defer dp.broadcasts.mu.Unlock()
	out := make([]string, 0, len(dp.broadcasts.runs))
	for id := range dp.broadcasts.runs {
		out = append(out, id)
	}
	return out
}

// StopBroadcast ends a batch after the group it is sending to now.
func (dp *Deps) StopBroadcast(id string) bool {
	if dp.broadcasts == nil {
		return false
	}
	dp.broadcasts.mu.Lock()
	defer dp.broadcasts.mu.Unlock()
	stop, ok := dp.broadcasts.runs[id]
	if ok {
		stop()
	}
	return ok
}
