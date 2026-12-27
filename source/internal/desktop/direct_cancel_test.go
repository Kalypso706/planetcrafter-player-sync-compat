package desktop

import (
	"context"
	"errors"
	"testing"
)

func TestDirectRejectInvalidRequests(t *testing.T) {
	for _, request := range []string{`["../unexpected.dll"]`, `["a","a"]`, `["optional"]`} {
		w := &directWire{frames: make(chan []byte, 1), opened: make(chan struct{}), closed: make(chan struct{})}
		close(w.opened)
		w.frames <- []byte(request)
		if e := w.serve(t.Context(), map[string][]byte{"a": {1}, "b": {2}}); !errors.Is(e, errDirectData) {
			t.Fatal(e)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := &directWire{}
	if _, e := w.fetch(ctx, syncPreview{}, nil); !errors.Is(e, errDirectLink) {
		t.Fatal(e)
	}
}
