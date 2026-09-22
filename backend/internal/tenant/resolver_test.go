package tenant

import (
	"testing"
	"time"
)

func TestResolver_StatusDownWhenNoConn(t *testing.T) {
	r := NewResolver(nil)
	st := r.Status()
	if st.Up {
		t.Fatal("expected down with nil conn")
	}
}

func TestResolver_SetLastErrorSurfaced(t *testing.T) {
	r := NewResolver(nil)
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
	r := NewResolver(nil)
	ts := time.Now().UTC().Truncate(time.Second)
	r.SetLastReconcileAt(ts)
	if got := r.Status().LastReconcileAt; !got.Equal(ts) {
		t.Fatalf("expected %v, got %v", ts, got)
	}
}

func TestResolver_PushNilConnUnreachable(t *testing.T) {
	r := NewResolver(nil)
	if err := r.Push(t.Context(), "jwt"); err == nil {
		t.Fatal("expected error on nil conn")
	}
}
