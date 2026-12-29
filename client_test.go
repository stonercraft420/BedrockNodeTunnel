package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIsValidToken(t *testing.T) {
	cases := map[string]bool{
		"abc123":                              true,
		strings.Repeat("a", maxTokenLength):   true,
		strings.Repeat("a", maxTokenLength+1): false,
		"":                                    false,
		"has space":                           false,
		"tab\there":                           false,
		"caf\u00e9":                           false,
	}
	for in, want := range cases {
		if got := isValidToken(in); got != want {
			t.Errorf("isValidToken(len=%d) = %v, want %v", len(in), got, want)
		}
	}
}

func TestReadToken(t *testing.T) {
	long := strings.Repeat("A", 300)
	if tok, ok := readToken(strings.NewReader(long + "\n")); !ok || tok != long {
		t.Fatalf("300-char token not read intact (ok=%v len=%d)", ok, len(tok))
	}
	if _, ok := readToken(strings.NewReader(strings.Repeat("A", maxTokenLength+1))); ok {
		t.Fatal("oversized token must be rejected, not truncated")
	}
	if _, ok := readToken(strings.NewReader("bad token")); ok {
		t.Fatal("token with a space must be rejected")
	}
}

func TestTokenPathOrderAndRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("AppData", home)

	paths := candidateTokenPaths()
	if len(paths) < 2 || !strings.Contains(paths[len(paths)-1], "bedrocknode-tunnel") {
		t.Fatalf("config dir fallback must come last: %v", paths)
	}

	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(t.TempDir())

	saved := saveToken("fresh-config")
	if saved == "" || saved == tokenSaveFile {
		t.Fatalf("token should be saved in the config dir, got %q", saved)
	}
	if got, from := loadSavedToken(); got != "fresh-config" || from != saved {
		t.Fatalf("config token should load when no local file exists, got %q from %q", got, from)
	}

	if err := os.WriteFile(tokenSaveFile, []byte("local-override"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, from := loadSavedToken(); got != "local-override" || from != tokenSaveFile {
		t.Fatalf("local cwd token must win over config dir token, got %q from %q", got, from)
	}

	clearSavedTokens()
	if got, _ := loadSavedToken(); got != "" {
		t.Fatalf("tokens not cleared, still got %q", got)
	}
}

func TestValidateWebURL(t *testing.T) {
	if got, err := validateWebURL(" https://bedrocknode.net/ "); err != nil || got != "https://bedrocknode.net" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{"ftp://x", "bedrocknode.net", "https://", ""} {
		if _, err := validateWebURL(bad); err == nil {
			t.Errorf("validateWebURL(%q) should fail", bad)
		}
	}
}

func TestFramedPacketRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	payload := []byte("hello")
	if err := writeFramedPacket(&buf, payload); err != nil {
		t.Fatal(err)
	}
	got, err := readFramedPacket(&buf)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("got %q, %v", got, err)
	}
	if err := writeFramedPacket(&buf, make([]byte, 70000)); err == nil {
		t.Fatal("oversized packet must be rejected")
	}
}

func TestResolveNodeInputBuiltins(t *testing.T) {
	liveNodesMu.Lock()
	liveRegionNodes = append([]RegionNode(nil), defaultRegionNodes...)
	liveNodesFetched = time.Now()
	liveNodesMu.Unlock()

	cases := map[string]struct {
		code string
		ctrl string
	}{
		"CHI":     {"CHI", "45.63.71.52:7000"},
		"chicago": {"CHI", "45.63.71.52:7000"},
		"midwest": {"CHI", "45.63.71.52:7000"},
		"mtrl":    {"US", "51.222.142.179:7000"},
		"dallas":  {"TX", "216.128.129.60:7000"},
	}
	for in, want := range cases {
		got := resolveNodeInput(in)
		if got.Code != want.code || got.ControlAddr != want.ctrl {
			t.Errorf("resolveNodeInput(%q) = (%s, %s), want (%s, %s)", in, got.Code, got.ControlAddr, want.code, want.ctrl)
		}
	}
}

type countingWriter struct {
	buf    bytes.Buffer
	writes int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.writes++
	return c.buf.Write(p)
}

func TestFramedPacketSingleWriteAndInto(t *testing.T) {
	cw := &countingWriter{}
	small := []byte("bedrock-udp-packet")
	if err := writeFramedPacket(cw, small); err != nil {
		t.Fatal(err)
	}
	if cw.writes != 1 {
		t.Fatalf("expected 1 write for small packet, got %d", cw.writes)
	}

	large := bytes.Repeat([]byte("X"), 4096)
	if err := writeFramedPacket(cw, large); err != nil {
		t.Fatal(err)
	}
	if cw.writes != 2 {
		t.Fatalf("expected 2 total writes after large packet, got %d", cw.writes)
	}

	reuse := make([]byte, 65535)
	got1, err := readFramedPacketInto(&cw.buf, reuse)
	if err != nil || !bytes.Equal(got1, small) {
		t.Fatalf("readFramedPacketInto small failed: %v", err)
	}
	got2, err := readFramedPacketInto(&cw.buf, reuse)
	if err != nil || !bytes.Equal(got2, large) {
		t.Fatalf("readFramedPacketInto large failed: %v", err)
	}
}

func TestReplaceAllIPs(t *testing.T) {
	in := []byte("candidate:1 1 udp 100 51.222.142.179 47334 typ host")
	unchanged := replaceAllIPs(in, [][]byte{[]byte("1.2.3.4")}, []byte("45.63.71.52"))
	if !bytes.Equal(unchanged, in) {
		t.Fatalf("unexpected change: %q", unchanged)
	}
	changed := replaceAllIPs(in, [][]byte{[]byte("51.222.142.179")}, []byte("45.63.71.52"))
	if !bytes.Contains(changed, []byte("45.63.71.52")) || bytes.Contains(changed, []byte("51.222.142.179")) {
		t.Fatalf("replacement failed: %q", changed)
	}
}
