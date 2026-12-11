package sandbox

import (
	"errors"
	"strings"
	"testing"
)

func TestIsConmonNoise(t *testing.T) {
	noisy := errors.New(`container create failed (no logs from conmon): conmon bytes "": readObjectStart: expect { or n, but found <NUL>`)
	if !isConmonNoise(noisy) {
		t.Fatal("expected conmon placeholder to be detected")
	}
	real := errors.New("OCI runtime error: krun: mount `/x` to `y`: Not a directory")
	if isConmonNoise(real) {
		t.Fatal("real runtime error must not be treated as noise")
	}
	if isConmonNoise(nil) {
		t.Fatal("nil error is not noise")
	}
}

func TestParseRuntimeLogPrefersKrunError(t *testing.T) {
	log := "level=debug msg=\"starting container\"\n" +
		"krun: mount `/etc/hostname` to `home/agent/.config/opencode`: Not a directory\n" +
		"level=error msg=\"something else failed later\"\n"
	got := parseRuntimeLog([]byte(log))
	if !strings.Contains(got, "krun: mount") || !strings.Contains(got, "Not a directory") {
		t.Fatalf("expected krun line, got %q", got)
	}
}

func TestParseRuntimeLogFallbacks(t *testing.T) {
	if got := parseRuntimeLog([]byte("")); got != "" {
		t.Fatalf("empty log should give empty detail, got %q", got)
	}
	if got := parseRuntimeLog([]byte("some error happened\n")); !strings.Contains(got, "error") {
		t.Fatalf("expected error line, got %q", got)
	}
}
