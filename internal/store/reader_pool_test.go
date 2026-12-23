package store

import (
	"context"
	"path/filepath"
	"testing"
)

// Every pooled reader must refuse writes, not only the first connection.
func TestEveryReaderConnectionIsReadOnly(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Options{AppDataPath: filepath.Join(t.TempDir(), "ro.sqlite"), ReaderConns: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for i := range 4 {
		conn, err := db.reader.Conn(ctx) // held, so each round gets a new connection
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.ExecContext(ctx, `CREATE TABLE should_fail (id INTEGER)`); err == nil {
			t.Fatalf("reader connection %d accepted a write", i)
		}
	}
}
