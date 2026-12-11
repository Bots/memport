package router

import "testing"

func TestNewDefaultThreshold(t *testing.T) {
	r := New(0)
	short := "short note, under the line"
	if r.RouteWrite(short).SuggestWiki {
		t.Fatalf("short text should not trigger wiki suggestion")
	}
	long := make([]byte, DefaultWikiLengthThreshold)
	for i := range long {
		long[i] = 'x'
	}
	if !r.RouteWrite(string(long)).SuggestWiki {
		t.Fatalf("text at the default threshold should trigger wiki suggestion")
	}
}

func TestNewCustomThreshold(t *testing.T) {
	r := New(10)
	d := r.RouteWrite("this is eleven")
	if !d.SuggestWiki {
		t.Fatalf("11-char text should clear a threshold of 10")
	}
}

func TestMyFieldIsFact(t *testing.T) {
	r := New(0)
	d := r.RouteWrite("my favorite editor is neovim")
	if len(d.Facts) != 1 {
		t.Fatalf("got %d facts, want 1: %+v", len(d.Facts), d.Facts)
	}
	f := d.Facts[0]
	if f.Entity != "self" || f.Key != "favorite_editor" || f.Value != "neovim" {
		t.Fatalf("unexpected fact: %+v", f)
	}
}

func TestPossessiveFact(t *testing.T) {
	r := New(0)
	d := r.RouteWrite("jane's email is jane@example.com")
	if len(d.Facts) != 1 {
		t.Fatalf("got %d facts, want 1", len(d.Facts))
	}
	f := d.Facts[0]
	if f.Entity != "jane" || f.Key != "email" || f.Value != "jane@example.com" {
		t.Fatalf("unexpected fact: %+v", f)
	}
}

func TestCallMeFact(t *testing.T) {
	r := New(0)
	d := r.RouteWrite("call me John")
	if len(d.Facts) != 1 {
		t.Fatalf("got %d facts, want 1", len(d.Facts))
	}
	f := d.Facts[0]
	if f.Entity != "self" || f.Key != "name" || f.Value != "John" {
		t.Fatalf("unexpected fact: %+v", f)
	}
}

func TestLiveInFact(t *testing.T) {
	r := New(0)
	d := r.RouteWrite("I live in Denver")
	if len(d.Facts) != 1 {
		t.Fatalf("got %d facts, want 1", len(d.Facts))
	}
	f := d.Facts[0]
	if f.Entity != "self" || f.Key != "location" || f.Value != "Denver" {
		t.Fatalf("unexpected fact: %+v", f)
	}
}

func TestUseForFact(t *testing.T) {
	r := New(0)
	d := r.RouteWrite("I use neovim for Go")
	if len(d.Facts) != 1 {
		t.Fatalf("got %d facts, want 1: %+v", len(d.Facts), d.Facts)
	}
	f := d.Facts[0]
	if f.Entity != "self" || f.Key != "tool_for_go" || f.Value != "neovim" {
		t.Fatalf("unexpected fact: %+v", f)
	}
}

func TestPreferOverFact(t *testing.T) {
	r := New(0)
	d := r.RouteWrite("I prefer tabs over spaces")
	if len(d.Facts) != 1 {
		t.Fatalf("got %d facts, want 1: %+v", len(d.Facts), d.Facts)
	}
	f := d.Facts[0]
	if f.Entity != "self" || f.Key != "prefers_over_spaces" || f.Value != "tabs" {
		t.Fatalf("unexpected fact: %+v", f)
	}
}

func TestNonFactSentenceHasNoFacts(t *testing.T) {
	r := New(0)
	d := r.RouteWrite("the weather today was pretty rough across the whole region")
	if len(d.Facts) != 0 {
		t.Fatalf("expected no facts, got %+v", d.Facts)
	}
	if !d.StoreInVector {
		t.Fatalf("non-fact text should still go to the vector tier")
	}
}

func TestFixedKeyPatternsTakePriorityOverTwoValue(t *testing.T) {
	// "call me John" must not accidentally fall through to the
	// looser two-value patterns and produce a different fact.
	r := New(0)
	d := r.RouteWrite("call me John")
	if len(d.Facts) != 1 {
		t.Fatalf("expected exactly one fact, got %+v", d.Facts)
	}
}
