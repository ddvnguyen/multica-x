package daemon

import (
	"testing"
)

func TestRunLease_AcceptExtensionEarly(t *testing.T) {
	l := newRunLease("task-1")
	nonce := "ext-early"
	l.setPendingNonce(nonce)
	ok, status, msg := l.acceptExtension(nonce, "progress")
	if !ok {
		t.Fatalf("early extend rejected: %d %s", status, msg)
	}
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	if l.extensionCount() != 1 {
		t.Fatalf("extensions = %d", l.extensionCount())
	}
}

func TestRunLease_AcceptExtensionInvalidNonce(t *testing.T) {
	l := newRunLease("task-1")
	l.setPendingNonce("ext-early")
	ok, status, _ := l.acceptExtension("wrong", "progress")
	if ok {
		t.Fatal("invalid nonce accepted")
	}
	if status != 409 {
		t.Fatalf("status = %d", status)
	}
}

func TestRunLease_AcceptExtensionNoNotice(t *testing.T) {
	l := newRunLease("task-1")
	ok, status, _ := l.acceptExtension("ext", "progress")
	if ok {
		t.Fatal("extend with no notice accepted")
	}
	if status != 409 {
		t.Fatalf("status = %d", status)
	}
}

func TestRunLease_MarkExpiredBlocksExtend(t *testing.T) {
	l := newRunLease("task-1")
	nonce := "ext-1"
	l.issueNotice(nonce, 0) // grace 0 -> immediate? graceExpires now
	l.markExpired()
	ok, status, _ := l.acceptExtension(nonce, "progress")
	if ok {
		t.Fatal("extend after expiry accepted")
	}
	if status != 410 {
		t.Fatalf("status = %d", status)
	}
}
