//go:build windows

package desktopruntime

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestApplyNamedTunnelProtocolFallback(t *testing.T) {
	base := []string{"cloudflared.exe", "tunnel", "--metrics", "127.0.0.1:1234", "--protocol", "auto", "run"}

	t.Setenv("TUNNEL_TRANSPORT_PROTOCOL", "")
	if got, changed := applyNamedTunnelProtocolFallback(base, 0); changed || !reflect.DeepEqual(got, base) {
		t.Fatalf("recoveries=0 unexpectedly changed: %v (%v)", got, changed)
	}
	if got, changed := applyNamedTunnelProtocolFallback(base, 1); changed || !reflect.DeepEqual(got, base) {
		t.Fatalf("recoveries=1 unexpectedly changed: %v (%v)", got, changed)
	}

	got, changed := applyNamedTunnelProtocolFallback(base, 2)
	want := []string{"cloudflared.exe", "tunnel", "--metrics", "127.0.0.1:1234", "--protocol", "http2", "run"}
	if !changed || !reflect.DeepEqual(got, want) {
		t.Fatalf("recoveries=2 fallback = %v (changed=%v), want %v", got, changed, want)
	}

	t.Setenv("TUNNEL_TRANSPORT_PROTOCOL", "quic")
	if got, changed := applyNamedTunnelProtocolFallback(base, 5); changed || !reflect.DeepEqual(got, base) {
		t.Fatalf("explicit env override must block fallback: %v (%v)", got, changed)
	}
}

func TestManifestTunnelProtocolPersistenceAndValidation(t *testing.T) {
	root := t.TempDir()
	manifest := Manifest{
		SchemaVersion:   SchemaVersion,
		AgentDockBinary: filepath.Join(root, "agentdock.exe"),
		Host:            "127.0.0.1",
		Port:            28765,
		LocalMCPURL:     "http://127.0.0.1:28765/mcp",
		TunnelMode:      "named",
		TunnelProtocol:  "http2",
		PublicURL:       "https://tunnel.example.invalid",
	}
	if err := Save(filepath.Join(root, "runtime.json"), manifest); err != nil {
		t.Fatal(err)
	}
	componentRoot := filepath.Join(root, "components", "cloudflared")
	binary := filepath.Join(componentRoot, "versions", "2026.12.2", "cloudflared.exe")
	if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("test binary")
	if err := os.WriteFile(binary, content, 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := fmt.Sprintf(`{"schema_version":1,"component":"cloudflared","version":"2026.12.2","sha256":"%x"}`, sha256.Sum256(content))
	if err := os.WriteFile(filepath.Join(componentRoot, "active.json"), []byte(pointer), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeProtectedText(filepath.Join(root, "cloudflared-token.dpapi"), "isolated-token", tunnelTokenEntropy); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TUNNEL_TRANSPORT_PROTOCOL", "")
	t.Setenv("TUNNEL_DNS_RESOLVER_ADDRS", "")
	cmd, err := namedTunnelCommand(context.Background(), tunnelRuntime{root: root}, 12345, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(cmd.Args, " ")
	if !strings.Contains(args, "--protocol http2 run") {
		t.Fatalf("persisted manifest tunnel_protocol=http2 not applied: %s", args)
	}

	invalid := manifest
	invalid.TunnelProtocol = "sctp"
	if err := invalid.Validate(); err == nil {
		t.Fatal("invalid tunnel_protocol must fail validation")
	}
}

func TestCoreProcessRunningWithSelfAndDetachedFlags(t *testing.T) {
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	manifest := Manifest{
		SchemaVersion:   SchemaVersion,
		AgentDockBinary: selfExe,
		Host:            "127.0.0.1",
		Port:            28765,
		LocalMCPURL:     "http://127.0.0.1:28765/mcp",
		TunnelMode:      "none",
	}

	if running, err := coreProcessRunning(root, manifest); err != nil || running {
		t.Fatalf("external coreProcessRunning must exclude self: running=%v err=%v", running, err)
	}
	if running, err := coreProcessRunningWithSelf(root, manifest, true); err != nil || !running {
		t.Fatalf("in-process coreProcessRunningWithSelf must include self: running=%v err=%v", running, err)
	}

	// Even with includeSelf=true, an explicitly excluded PID (e.g. tunnel supervisor) stays excluded.
	ids, err := processIDsAtPathsWithOptions([]string{selfExe}, map[uint32]struct{}{uint32(os.Getpid()): {}}, true)
	if err != nil || len(ids) != 0 {
		t.Fatalf("excluded self PID must stay excluded even with includeSelf: ids=%v err=%v", ids, err)
	}

	withBreakaway := detachedCreationFlags(true)
	if withBreakaway&windows.CREATE_BREAKAWAY_FROM_JOB == 0 {
		t.Fatalf("detachedCreationFlags(true) missing CREATE_BREAKAWAY_FROM_JOB: %#x", withBreakaway)
	}
	withoutBreakaway := detachedCreationFlags(false)
	if withoutBreakaway&windows.CREATE_BREAKAWAY_FROM_JOB != 0 {
		t.Fatalf("detachedCreationFlags(false) unexpectedly set CREATE_BREAKAWAY_FROM_JOB: %#x", withoutBreakaway)
	}
}
