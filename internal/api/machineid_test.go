package api

import (
	"bytes"
	"errors"
	"io/fs"
	"testing"
)

// skipIfNoMachineID skips minimal environments (e.g. bare containers) that have
// no machine identity at all; the failure is then an environment property, not
// a bug in machineID.
func skipIfNoMachineID(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("no machine identity on this host: %v", err)
	}
}

func TestMachineIDNonEmpty(t *testing.T) {
	id, err := machineID()
	skipIfNoMachineID(t, err)
	if err != nil {
		t.Fatalf("machineID: %v", err)
	}
	if len(id) == 0 {
		t.Fatal("machineID returned empty bytes")
	}
}

func TestDeriveKeyDeterministic(t *testing.T) {
	k1, err := deriveKey()
	skipIfNoMachineID(t, err)
	if err != nil {
		t.Fatalf("deriveKey: %v", err)
	}
	if len(k1) != 32 {
		t.Fatalf("key length = %d, want 32", len(k1))
	}
	k2, err := deriveKey()
	if err != nil {
		t.Fatalf("deriveKey (second): %v", err)
	}
	if !bytes.Equal(k1, k2) {
		t.Fatal("deriveKey is not deterministic")
	}
}
