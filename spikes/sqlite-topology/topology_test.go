package topology

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	_ "modernc.org/sqlite"
)

func openStore(t testing.TB, path string) (*sql.DB, *sqlstore.Container) {
	t.Helper()
	dsn := filepath.ToSlash(path) + "?_pragma=foreign_keys(ON)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(8)
	container := sqlstore.NewWithDB(db, "sqlite", nil)
	if err = container.Upgrade(context.Background()); err != nil {
		db.Close()
		t.Fatalf("sqlstore upgrade: %v", err)
	}
	return db, container
}

func TestSqlstoreDialect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dialect.db")
	db, container := openStore(t, path)
	defer db.Close()
	ctx := context.Background()
	store := sqlstore.NewSQLStore(container, types.JID{})
	deviceID := types.NewJID("15550000000", types.DefaultUserServer)
	device := container.NewDevice()
	device.ID = &deviceID
	device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	if err := device.Save(context.Background()); err != nil {
		t.Fatal(err)
	}
	store = sqlstore.NewSQLStore(container, deviceID)
	if err := store.PutSession(ctx, "dialect-test@s.whatsapp.net", []byte("session")); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetSession(ctx, "dialect-test@s.whatsapp.net")
	if err != nil || string(got) != "session" {
		t.Fatalf("GetSession = %q, %v", got, err)
	}
	var journalMode string
	if err = db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	var busyTimeout int
	if err = db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	t.Logf("journal_mode=%s busy_timeout=%d", journalMode, busyTimeout)
	if journalMode != "wal" || busyTimeout < 10000 {
		t.Fatalf("pragmas not applied: journal_mode=%s busy_timeout=%d", journalMode, busyTimeout)
	}
}

func TestConcurrentTopology(t *testing.T) {
	path := filepath.Join(t.TempDir(), "load.db")
	db, container := openStore(t, path)
	defer db.Close()
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TABLE profiles (jid TEXT PRIMARY KEY, name TEXT NOT NULL, xp INTEGER NOT NULL, credits INTEGER NOT NULL); CREATE INDEX profiles_name_idx ON profiles(name)`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO profiles(jid,name,xp,credits) VALUES(?,?,0,1000)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10000; i++ {
		if _, err = stmt.Exec(fmt.Sprintf("user-%05d", i), fmt.Sprintf("name-%d", i%100)); err != nil {
			t.Fatal(err)
		}
	}
	if err = stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}

	deviceID := types.NewJID("15550000002", types.DefaultUserServer)
	device := container.NewDevice()
	device.ID = &deviceID
	device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	if err = device.Save(ctx); err != nil {
		t.Fatal(err)
	}
	wa := sqlstore.NewSQLStore(container, deviceID)
	const workers, duration = 12, 30 * time.Second
	var ops atomic.Int64
	var errorsMu sync.Mutex
	var errorsSeen []string
	var latenciesMu sync.Mutex
	var latencies []time.Duration
	addError := func(err error) { errorsMu.Lock(); errorsSeen = append(errorsSeen, err.Error()); errorsMu.Unlock() }
	start := make(chan struct{})
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(id+1), uint64(id+31)))
			<-start
			deadline := time.Now().Add(duration)
			for time.Now().Before(deadline) {
				idx := rng.IntN(10000)
				jid := fmt.Sprintf("user-%05d", idx)
				began := time.Now()
				var credits int
				if err := db.QueryRowContext(ctx, `SELECT credits FROM profiles WHERE jid=?`, jid).Scan(&credits); err != nil {
					addError(err)
					continue
				}
				latenciesMu.Lock()
				latencies = append(latencies, time.Since(began))
				latenciesMu.Unlock()
				// A debit and credit in one transaction conserve total credits deterministically.
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					addError(err)
					continue
				}
				from, to := fmt.Sprintf("user-%05d", idx), fmt.Sprintf("user-%05d", (idx+1)%10000)
				if _, err = tx.ExecContext(ctx, `UPDATE profiles SET credits=credits-1 WHERE jid=?`, from); err == nil {
					_, err = tx.ExecContext(ctx, `UPDATE profiles SET credits=credits+1 WHERE jid=?`, to)
				}
				if err == nil {
					err = tx.Commit()
				} else {
					_ = tx.Rollback()
				}
				if err != nil {
					addError(err)
					continue
				}
				key := fmt.Sprintf("peer-%d@s.whatsapp.net", id)
				if err = wa.PutSession(ctx, key, []byte(fmt.Sprintf("session-%d", ops.Load()))); err != nil {
					addError(err)
					continue
				}
				if _, err = wa.GetSession(ctx, key); err != nil {
					addError(err)
					continue
				}
				ops.Add(1)
			}
		}(worker)
	}
	close(start)
	wg.Wait()
	if len(errorsSeen) > 0 {
		t.Fatalf("database errors (%d): %s", len(errorsSeen), strings.Join(errorsSeen[:min(10, len(errorsSeen))], " | "))
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	percentile := func(p int) time.Duration { return latencies[(len(latencies)-1)*p/100] }
	var sum int64
	if err = db.QueryRow(`SELECT SUM(credits) FROM profiles`).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err = db.QueryRow(`SELECT COUNT(*) FROM profiles`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 10000 || sum != 10000000 {
		t.Fatalf("integrity: rows=%d credits_sum=%d", rows, sum)
	}
	var waRows int
	if err = db.QueryRow(`SELECT COUNT(*) FROM whatsmeow_sessions`).Scan(&waRows); err != nil {
		t.Fatal(err)
	}
	if waRows == 0 {
		t.Fatal("no whatsmeow session writes")
	}
	t.Logf("ops=%d point_lookup_samples=%d p50=%s p99=%s errors=%d profiles=%d credits_sum=%d whatsmeow_sessions=%d", ops.Load(), len(latencies), percentile(50), percentile(99), len(errorsSeen), rows, sum, waRows)
}

func TestRestartRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recovery.db")
	db, container := openStore(t, path)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TABLE profiles (jid TEXT PRIMARY KEY, name TEXT, xp INTEGER, credits INTEGER); INSERT INTO profiles VALUES('recovery-user','saved',7,42)`); err != nil {
		t.Fatal(err)
	}
	wa := sqlstore.NewSQLStore(container, types.JID{})
	deviceID := types.NewJID("15550000003", types.DefaultUserServer)
	device := container.NewDevice()
	device.ID = &deviceID
	device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	if err := device.Save(ctx); err != nil {
		t.Fatal(err)
	}
	wa = sqlstore.NewSQLStore(container, deviceID)
	if err := wa.PutSession(ctx, "restart@s.whatsapp.net", []byte("persisted")); err != nil {
		t.Fatal(err)
	}
	if err := container.Close(); err != nil {
		t.Fatal(err)
	}
	db, container = openStore(t, path)
	defer container.Close()
	defer db.Close()
	wa = sqlstore.NewSQLStore(container, deviceID)
	var name string
	var credits int
	if err := db.QueryRow(`SELECT name,credits FROM profiles WHERE jid='recovery-user'`).Scan(&name, &credits); err != nil || name != "saved" || credits != 42 {
		t.Fatalf("profile recovery: %q %d, %v", name, credits, err)
	}
	got, err := wa.GetSession(ctx, "restart@s.whatsapp.net")
	if err != nil || string(got) != "persisted" {
		t.Fatalf("session recovery: %q %v", got, err)
	}
}

func BenchmarkPointLookup(b *testing.B) {
	path := filepath.Join(b.TempDir(), "bench.db")
	db, err := sql.Open("sqlite", filepath.ToSlash(path)+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TABLE profiles(jid TEXT PRIMARY KEY, credits INTEGER);`); err != nil {
		b.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO profiles VALUES('bench-user',100)`); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var credits int
		if err = db.QueryRow(`SELECT credits FROM profiles WHERE jid='bench-user'`).Scan(&credits); err != nil {
			b.Fatal(err)
		}
	}
}
