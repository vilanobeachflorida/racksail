package system

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestPaced(t *testing.T) {
	var buf bytes.Buffer
	if w := Paced(context.Background(), &buf, 0); w != &buf {
		t.Error("no rate paces anyway")
	}
	w := Paced(context.Background(), &buf, 64<<10)
	start := time.Now()
	chunk := make([]byte, 8<<10)
	for range 4 {
		if _, err := w.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	// 32 KiB at 64 KiB a second take half a second.
	if took := time.Since(start); took < 450*time.Millisecond || buf.Len() != 32<<10 {
		t.Errorf("32 KiB took %v, wrote %d", took, buf.Len())
	}

	ctx, cancel := context.WithCancel(context.Background())
	w = Paced(ctx, &buf, 1)
	cancel()
	if n, err := w.Write(chunk); n != len(chunk) || err == nil {
		t.Errorf("a write after the context ended: %d, %v", n, err)
	}
}
