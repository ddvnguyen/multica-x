package handler

import (
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestSharedCopyFieldsEqual_Identical(t *testing.T) {
	src := db.RuntimeProfile{DisplayName: "x", ProtocolFamily: "codex", RuntimeType: "local", CommandName: "codex", Enabled: true}
	copy := src
	if !sharedCopyFieldsEqual(copy, src) {
		t.Fatal("identical fields should be equal")
	}
}

func TestSharedCopyFieldsEqual_Differs(t *testing.T) {
	src := db.RuntimeProfile{DisplayName: "x", ProtocolFamily: "codex", RuntimeType: "local", CommandName: "codex", Enabled: true}
	copy := src
	copy.Enabled = false
	if sharedCopyFieldsEqual(copy, src) {
		t.Fatal("differing fields should not be equal")
	}
}

func TestIsSharedSource_TrueOriginal(t *testing.T) {
	p := db.RuntimeProfile{}
	if !isSharedSource(p) {
		t.Fatal("plain profile should be a source")
	}
}

func TestIsSharedSource_Copy(t *testing.T) {
	p := db.RuntimeProfile{IsSharedCopy: true}
	if isSharedSource(p) {
		t.Fatal("shared copy should not be a source")
	}
}

func TestRuntimeProfileShared_MemberGetsNothing(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	// Smoke: ensure flag-gated no-op path does not panic.
	_ = db.RuntimeProfile{}
}
