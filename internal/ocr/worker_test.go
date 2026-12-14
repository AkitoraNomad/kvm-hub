package ocr

import (
	"context"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWorker(t *testing.T) {
	// A stand-in worker checks the exact four pixels, not just dimensions.
	path := filepath.Join(t.TempDir(), "worker")
	script := `#!/usr/bin/env python3
import sys,json
for i,header in enumerate(sys.stdin.buffer):
    h=json.loads(header)
    assert h["width"]==h["height"]==2 and h["version"]==1
    assert sys.stdin.buffer.read(4)==bytes([5,6,9,10])
    assert h["mode"]==("sparse" if i==0 else "block")
    print(json.dumps([dict(bounds=[0,0,2,2], text=str(i),confidence=.91)]),flush=True)
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	g := image.NewGray(image.Rect(0, 0, 4, 4))
	for i := range g.Pix {
		g.Pix[i] = byte(i)
	}
	r := image.Rect(1, 1, 3, 3)
	w := &worker{path: path}
	defer w.close()
	items, err := w.Recognize(t.Context(), g, r)
	if err != nil || len(items) != 1 || items[0].Bounds.Rect() != r || items[0].Text != "0" {
		t.Fatal(items, err)
	}
	items, err = w.RecognizeBlock(t.Context(), g, r)
	if err != nil || items[0].Text != "1" {
		t.Fatal(items, err)
	}
	w.close()
	if _, err = w.Recognize(t.Context(), g, r); err == nil {
		t.Fatal("closed worker accepted request")
	}
}

func TestWorkerRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker")
	w := &worker{path: path}
	defer w.close()
	g := image.NewGray(image.Rect(0, 0, 4, 4))
	for i, script := range []string{"exec sleep 4", `echo '[{"bounds":[0,0,8,8],"text":"bad"}]'`, "echo '[]'"} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nread header\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		_, err := w.Recognize(ctx, g, g.Rect)
		cancel()
		if i == 0 && err != context.DeadlineExceeded || i == 1 && err == nil || i == 2 && err != nil {
			t.Fatal(i, err)
		}
	}
}
