package gadx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// RenderContext aborts a template that never ends when its context is done:
// the error the context's.
func TestRenderContextAborts(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "t.gadx")
	if err := os.WriteFile(p, []byte("@main\n    ~ for { }\n    p x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		var buf bytes.Buffer
		done <- newTestRender(t, dir).RenderContext(ctx, &buf, p, nil)
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the deadline", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not aborted")
	}
	// and a template that ends, drawn as by Render
	if err := os.WriteFile(p, []byte("@main\n    p x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := newTestRender(t, dir).RenderContext(context.Background(), &buf, p, nil); err != nil || buf.String() != "<p>x</p>" {
		t.Errorf("%q %v", buf.String(), err)
	}
}
