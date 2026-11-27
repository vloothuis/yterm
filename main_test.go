package main

import (
	"slices"
	"testing"
	"time"
)

func TestChildEnvDropsToken(t *testing.T) {
	got := childEnv([]string{"HOME=/h", "YONDER_TOKEN=secret", "YONDER_RELAY=r"})
	if !slices.Equal(got, []string{"HOME=/h", "YONDER_RELAY=r"}) {
		t.Fatalf("env: %v", got)
	}
}

func TestCleanDropsFormatCharacters(t *testing.T) {
	if got := clean("a\x1b[2Jb‮c⁦d e", 60); got != "a[2Jbcde" {
		t.Fatalf("clean: %q", got)
	}
}

func TestKeyAnswersOnlyItsPrompt(t *testing.T) {
	c := &console{}
	if c.answer('y') {
		t.Fatal("key taken with no prompt open")
	}
	first := make(chan byte, 1)
	c.answers, c.armed = first, time.Now().Add(time.Hour)
	if c.answer('y') {
		t.Fatal("key taken before the prompt was armed")
	}
	c.armed = time.Now()
	if !c.answer('y') || c.answer('y') {
		t.Fatal("prompt must take exactly one key")
	}
	// The prompt ends without reading its key; a new prompt starts empty.
	second := make(chan byte, 1)
	c.answers = second
	select {
	case <-second:
		t.Fatal("stale key reached a new prompt")
	default:
	}
}
