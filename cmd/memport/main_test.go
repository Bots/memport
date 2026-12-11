package main

import (
	"flag"
	"testing"
)

func TestParseFlagsHandlesFlagAfterPositional(t *testing.T) {
	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	entity := fs.String("entity", "self", "")
	source := fs.String("source", "cli", "")
	root := fs.String("root", "default-root", "")

	if err := parseFlags(fs, []string{"some text here", "--entity", "jane", "--root", "/tmp/x"}); err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if fs.NArg() != 1 || fs.Arg(0) != "some text here" {
		t.Fatalf("positional arg wrong: NArg=%d Arg(0)=%q", fs.NArg(), fs.Arg(0))
	}
	if *entity != "jane" {
		t.Fatalf("entity = %q, want jane (flag after positional must still apply)", *entity)
	}
	if *root != "/tmp/x" {
		t.Fatalf("root = %q, want /tmp/x (flag after positional must still apply)", *root)
	}
	if *source != "cli" {
		t.Fatalf("source = %q, want default cli", *source)
	}
}

func TestParseFlagsHandlesFlagsBeforePositional(t *testing.T) {
	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	root := fs.String("root", "default-root", "")
	if err := parseFlags(fs, []string{"--root", "/tmp/y", "some text here"}); err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if *root != "/tmp/y" {
		t.Fatalf("root = %q, want /tmp/y", *root)
	}
	if fs.NArg() != 1 || fs.Arg(0) != "some text here" {
		t.Fatalf("positional arg wrong: NArg=%d Arg(0)=%q", fs.NArg(), fs.Arg(0))
	}
}

func TestParseFlagsHandlesFlagsInterleavedWithMultiplePositionals(t *testing.T) {
	fs := flag.NewFlagSet("fact set", flag.ContinueOnError)
	root := fs.String("root", "default-root", "")
	if err := parseFlags(fs, []string{"self", "--root", "/tmp/z", "timezone", "MST"}); err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if *root != "/tmp/z" {
		t.Fatalf("root = %q, want /tmp/z", *root)
	}
	if fs.NArg() != 3 || fs.Arg(0) != "self" || fs.Arg(1) != "timezone" || fs.Arg(2) != "MST" {
		t.Fatalf("positional args wrong: %v", fs.Args())
	}
}

func TestParseFlagsHandlesBoolFlagAnywhere(t *testing.T) {
	fs := flag.NewFlagSet("curate", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "")
	model := fs.String("model", "default-model", "")
	if err := parseFlags(fs, []string{"--dry-run", "--model", "llama3.2:1b"}); err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if !*dryRun {
		t.Fatal("dry-run should be true")
	}
	if *model != "llama3.2:1b" {
		t.Fatalf("model = %q", *model)
	}
}

func TestParseFlagsHandlesEqualsForm(t *testing.T) {
	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	root := fs.String("root", "default-root", "")
	if err := parseFlags(fs, []string{"some text", "--root=/tmp/eq"}); err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if *root != "/tmp/eq" {
		t.Fatalf("root = %q, want /tmp/eq", *root)
	}
	if fs.NArg() != 1 || fs.Arg(0) != "some text" {
		t.Fatalf("positional wrong: %v", fs.Args())
	}
}

func TestParseFlagsUnknownFlagStillErrors(t *testing.T) {
	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	fs.String("root", "default-root", "")
	err := parseFlags(fs, []string{"some text", "--nonexistent", "value"})
	if err == nil {
		t.Fatal("expected an error for an unrecognized flag")
	}
}
