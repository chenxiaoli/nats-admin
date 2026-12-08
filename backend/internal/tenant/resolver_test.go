package tenant

import (
	"errors"
	"testing"
	"time"
)

func TestResolver_StatusDownWhenNoConn(t *testing.T) {
	r := NewResolver(nil, nil)
	st := r.Status()
	if st.Up {
		t.Fatal("expected down with nil conn")
	}
}

func TestResolver_SetLastErrorSurfaced(t *testing.T) {
	r := NewResolver(nil, nil)
	r.SetLastError("dial tcp: refused")
	st := r.Status()
	if st.Up || st.LastError != "dial tcp: refused" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.Since.IsZero() {
		t.Fatal("Since must be stamped on error")
	}
}

func TestResolver_LastReconcileAtRoundTrip(t *testing.T) {
	r := NewResolver(nil, nil)
	ts := time.Now().UTC().Truncate(time.Second)
	r.SetLastReconcileAt(ts)
	if got := r.Status().LastReconcileAt; !got.Equal(ts) {
		t.Fatalf("expected %v, got %v", ts, got)
	}
}

func TestResolver_PushNilConnUnreachable(t *testing.T) {
	r := NewResolver(nil, nil)
	if err := r.Push(t.Context(), "jwt"); err == nil {
		t.Fatal("expected error on nil conn")
	}
}

func TestResolver_DeleteNoSigner(t *testing.T) {
	r := NewResolver(nil, nil)
	err := r.Delete(t.Context(), "AKEY")
	if !errors.Is(err, ErrPushUnreachable) {
		t.Fatalf("expected ErrPushUnreachable, got %v", err)
	}
}

func TestResolver_DeleteSignsRequest(t *testing.T) {
	signer := &fakeSigner{}
	r := NewResolver(nil, signer)
	_ = r.Delete(t.Context(), "AKEY")
	if len(signer.keys) != 1 || signer.keys[0] != "AKEY" {
		t.Fatalf("expected the account key to be signed, got %v", signer.keys)
	}
}

type fakeSigner struct {
	keys []string
}

func (f *fakeSigner) SignDeleteRequest(pubKeys ...string) (string, error) {
	f.keys = append(f.keys, pubKeys...)
	return "signed-jwt", nil
}
