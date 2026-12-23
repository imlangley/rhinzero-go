package app

// Local app-runtime benchmarks: bounded scheduler lanes and the bot-action
// classification block. No App boot, WA socket, DB write or outbound send.

import (
	"context"
	"testing"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func BenchmarkLocalSchedulerSubmitRun(b *testing.B) {
	s := newScheduler(context.Background(), nil)
	b.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.close(ctx)
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		done := make(chan struct{})
		s.enqueue(s.ordinary, func(context.Context) { close(done) })
		<-done
	}
}

func BenchmarkLocalSchedulerAIFIFO(b *testing.B) {
	s := newScheduler(context.Background(), nil)
	b.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.close(ctx)
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		done := make(chan struct{})
		s.submit(laneAI, "bench-chat", func(context.Context) { close(done) }, func(context.Context) {})
		<-done
	}
}

func BenchmarkLocalSchedulerDrainQueued(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		s := newScheduler(context.Background(), nil)
		for j := 0; j < 8; j++ {
			s.enqueue(s.control, func(context.Context) {})
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := s.close(ctx); err != nil {
			cancel()
			b.Fatalf("close: %v", err)
		}
		cancel()
	}
}

func BenchmarkLocalBotActionBlock(b *testing.B) {
	text := &waE2E.Message{Conversation: proto.String("halo")}
	image := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}}
	wrapped := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: text}}
	b.Run("text", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if kind, ok := botActionSendKind(text); !ok || kind != "text" {
				b.Fatalf("text kind = %q %v", kind, ok)
			}
		}
	})
	b.Run("image", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if kind, ok := botActionSendKind(image); !ok || kind != "image" {
				b.Fatalf("image kind = %q %v", kind, ok)
			}
		}
	})
	b.Run("wrapper-unwrapped", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if kind, ok := botActionSendKind(wrapped); !ok || kind != "text" {
				b.Fatalf("wrapper kind = %q %v", kind, ok)
			}
		}
	})
}
