package startupdiag

import (
	"bytes"
	"log/slog"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProcessSessionIDAndLogAttrs(t *testing.T) {
	sessionID, ok := ProcessSessionID()
	if runtime.GOOS == "windows" {
		if !ok {
			t.Fatal("ProcessSessionID returned ok=false on Windows")
		}
		if sessionID == 0 {
			t.Log("running in Windows Session 0 (non-interactive)")
		}
	} else if ok {
		t.Fatalf("ProcessSessionID unexpectedly returned ok=true on %s", runtime.GOOS)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	Log(logger, "test-comp", "init", time.Now())
	out := buf.String()
	if runtime.GOOS == "windows" && !strings.Contains(out, `"windows_session_id"`) {
		t.Fatalf("expected windows_session_id in log output: %s", out)
	}
}
