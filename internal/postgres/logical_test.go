package postgres

import (
	"slices"
	"testing"
)

func TestSchemaDifferences(t *testing.T) {
	before := Schema{"table public.a": "1", "table public.b": "1", "index public.a_pkey": "1", "view public.v": "1"}
	after := Schema{"table public.a": "2", "index public.a_pkey": "1", "view public.v": "1", "function public.f()": "1", "constraint a_check": "1"}
	want := []string{"table public.a", "table public.b (gone)", "constraint a_check (new)", "function public.f() (new)"}
	if got := before.Differences(after); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := before.Differences(before); len(got) != 0 {
		t.Errorf("a schema differs from itself: %q", got)
	}
}
