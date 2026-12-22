//go:build windows

package desktopruntime

import (
	"reflect"
	"testing"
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
