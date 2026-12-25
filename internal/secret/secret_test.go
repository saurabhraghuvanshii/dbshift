package secret

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func box(t *testing.T, fill byte) *Box {
	t.Helper()
	b, err := NewBox(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealAndOpen(t *testing.T) {
	b := box(t, 1)
	first, second := b.Seal("a", "hunter2"), b.Seal("a", "hunter2")
	if bytes.Equal(first, second) || bytes.Contains(first, []byte("hunter2")) {
		t.Fatal("ciphertext repeats or contains the secret")
	}
	if got, err := b.Open("a", b.KeyID(), first); err != nil || got.Reveal() != "hunter2" {
		t.Fatalf("round trip failed: %v", err)
	}
	if _, err := b.Open("b", b.KeyID(), first); err == nil {
		t.Error("opened under another id")
	}
	other := box(t, 2)
	if _, err := other.Open("a", b.KeyID(), first); err == nil {
		t.Error("opened with another key")
	}
	first[len(first)-1] ^= 1
	if _, err := b.Open("a", b.KeyID(), first); err == nil {
		t.Error("opened damaged data")
	}
}

func TestNewBoxRejectsBadKeys(t *testing.T) {
	for _, key := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := NewBox(key); err == nil {
			t.Errorf("accepted %q", key)
		}
	}
}

func TestValueNeverPrints(t *testing.T) {
	type wrapper struct{ Password Value }
	w := wrapper{"hunter2"}
	encoded, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "direct", w.Password, "nested", w)
	out := fmt.Sprintf("%v %+v %#v %s %q ", w, w, w, w.Password, w.Password) + string(encoded) + log.String()
	if strings.Contains(out, "hunter2") {
		t.Fatalf("leaked: %s", out)
	}
	if err := json.Unmarshal([]byte(`{"Password":"typed"}`), &w); err != nil || w.Password.Reveal() != "typed" {
		t.Fatalf("cannot decode input: %v", err)
	}
}
