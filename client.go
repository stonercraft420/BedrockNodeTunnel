package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"
)

const (
	StreamTypeHTTP       = 0x01
	StreamTypeUDP        = 0x02
	StreamTypeTCP        = 0x03
	StreamTypeTCPMapped  = 0x04
	RawUDPMagicHeartbeat = 0x01
	RawUDPMagicData      = 0x02
	tokenSaveFile        = "bedrocknode-token.txt"
	nodeSaveFile         = "bedrocknode-node.txt"
	localLockAddr        = "127.0.0.1:47339"
	maxTokenLength       = 4096
	maxLogLines          = 6
	handshakeHint        = 5
)

var version = "v1.4.4"

var (
	errInvalidToken        = errors.New("invalid auth token rejected by server")
	errTunnelAlreadyActive = errors.New("tunnel is already running on another machine or window")
)

const (
	cReset  = "\033[0m"
	cBold   = "\033[1m"
	cGreen  = "\033[92m"
	cRed    = "\033[91m"
	cYellow = "\033[93m"
	cCyan   = "\033[96m"
	cGray   = "\033[90m"
	cWhite  = "\033[97m"
)

var ansiRegex = regexp.MustCompile(`\x1b\[[0-9;]*m`)

type ExtraTunnelInfo struct {
	Slot       int    `json:"slot"`
	Name       string `json:"name"`
	ServerType string `json:"server_type,omitempty"`
	LocalTCP   int    `json:"local_tcp"`
	TCPPort    int    `json:"tcp_port"`
	UDPStart   int    `json:"udp_start"`
	UDPEnd     int    `json:"udp_end"`
	Disabled   bool   `json:"disabled,omitempty"`
}

type TunnelDisplay struct {
	Slot       int
	RegionCode string
	PublicIP   string
	Name       string
	ServerType string
	PublicPort int
	LocalAddr  string
	UDPStart   int
	UDPEnd     int
	Disabled   bool
	Up         bool
}

type RegionStatus struct {
	Code        string
	Name        string
	ControlAddr string
	PublicIP    string
	State       string
	FastLaneOn  bool
	ConnectedAt time.Time
	Tunnels     []TunnelDisplay
}

type ConsoleDashboard struct {
	mu            sync.Mutex
	State         string
	HubName       string
	HubAddr       string
	BaseIP        string
	AlreadyMsg    string
	LatestVersion string
	FastLaneOn    bool
	LocalTCP      string
	LocalHost     string
	LocalUDP      string
	ServerUp      bool
	ClaimCode     string
	ClaimLinks    []string
	ConnectedAt   time.Time
	Logs          []string
	lastRawLog    string
	Headless      bool
	MultiRegion   bool
	RegionOrder   []string
	Regions       map[string]*RegionStatus
	Tunnels       []TunnelDisplay

	ActiveUDP  atomic.Int32
	BytesIn    atomic.Uint64
	BytesOut   atomic.Uint64
	UDPRefused atomic.Uint64

	UDPRefusedPort     int
	UDPRefusedAt       time.Time
	lastUDPRefusedLog  time.Time
	lastUDPRefusedPort int
}

var dash = &ConsoleDashboard{
	State:     "CONNECTING",
	HubName:   "Auto-Detecting Closest Hub...",
	LocalTCP:  "127.0.0.1:19132",
	LocalHost: "127.0.0.1",
	Regions:   make(map[string]*RegionStatus),
}

var jsonMode bool

type ClientHandshakeReq struct {
	Token    string `json:"token"`
	Version  string `json:"version"`
	Client   string `json:"client"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	WantJSON bool   `json:"want_json"`
}

type ServerHandshakeResp struct {
	OK              bool              `json:"ok"`
	Username        string            `json:"username"`
	RegionCode      string            `json:"region_code"`
	RegionLabel     string            `json:"region_label"`
	PublicIP        string            `json:"public_ip"`
	BaseDomain      string            `json:"base_domain"`
	Subdomain       string            `json:"subdomain"`
	CustomDomain    string            `json:"custom_domain,omitempty"`
	PrimaryName     string            `json:"primary_name,omitempty"`
	LocalTCP        int               `json:"local_tcp,omitempty"`
	PrimaryDisabled bool              `json:"primary_disabled,omitempty"`
	ServerType      string            `json:"server_type"`
	TCPPort         int               `json:"tcp_port"`
	UDPStart        int               `json:"udp_start"`
	UDPEnd          int               `json:"udp_end"`
	ServerProps     string            `json:"server_props"`
	GeyserConfig    string            `json:"geyser_config,omitempty"`
	ExtraTunnels    []ExtraTunnelInfo `json:"extra_tunnels,omitempty"`
}

func isInteractiveTTY() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func enableTerminalUI(title string) {
	if runtime.GOOS == "windows" {
		_ = exec.Command("reg", "add", `HKCU\Console`, "/v", "VirtualTerminalLevel", "/t", "REG_DWORD", "/d", "1", "/f").Run()
		if title != "" {
			_ = exec.Command("cmd", "/c", "title "+title).Run()
		}
	}
	fmt.Print("\033[?1049h\033[2J\033[H\033[?25l")
}

func restoreTerminalUI() {
	fmt.Print("\033[?25h\033[?1049l")
}

func emitJSONEvent(event string, data map[string]any) {
	if !jsonMode {
		return
	}
	if data == nil {
		data = make(map[string]any)
	}
	data["event"] = event
	data["timestamp"] = time.Now().Unix()
	if b, err := json.Marshal(data); err == nil {
		fmt.Println(string(b))
	}
}

func (d *ConsoleDashboard) Init(localTCP, localUDP, webURL string) {
	log.SetOutput(io.Discard)
	host, _, err := net.SplitHostPort(localTCP)
	if err != nil || host == "" {
		host = "127.0.0.1"
	}

	headless := !jsonMode && !isInteractiveTTY()

	d.mu.Lock()
	d.LocalTCP = localTCP
	d.LocalHost = host
	d.LocalUDP = localUDP
	d.Headless = headless
	if d.Regions == nil {
		d.Regions = make(map[string]*RegionStatus)
	}
	d.mu.Unlock()

	if !jsonMode && !headless {
		enableTerminalUI("Bedrock Node Tunnel " + version)
	}
	go d.backgroundLoop()
	go d.checkVPSVersion(webURL)
}

func normalizeVersion(v string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "v")
}

func isNewerVersion(remote, current string) bool {
	rParts := strings.Split(normalizeVersion(remote), ".")
	cParts := strings.Split(normalizeVersion(current), ".")
	maxLen := len(rParts)
	if len(cParts) > maxLen {
		maxLen = len(cParts)
	}
	for i := 0; i < maxLen; i++ {
		var rv, cv int
		if i < len(rParts) {
			_, _ = fmt.Sscanf(rParts[i], "%d", &rv)
		}
		if i < len(cParts) {
			_, _ = fmt.Sscanf(cParts[i], "%d", &cv)
		}
		if rv > cv {
			return true
		}
		if rv < cv {
			return false
		}
	}
	return false
}

func (d *ConsoleDashboard) checkVPSVersion(webURL string) {
	base := strings.TrimRight(webURL, "/")
	if base == "" {
		base = "https://bedrocknode.net"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(base + "/api/version")
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return
	}
	remoteVer := strings.TrimSpace(string(body))
	if remoteVer != "" && len(remoteVer) <= 16 && strings.HasPrefix(strings.ToLower(remoteVer), "v") &&
		isNewerVersion(remoteVer, version) {
		d.mu.Lock()
		d.LatestVersion = remoteVer
		d.mu.Unlock()
		d.Logf("New client version (%s) is available on %s", remoteVer, base)
	}
}

func (d *ConsoleDashboard) SetState(state, hubName, hubAddr string, fastLane bool) {
	d.mu.Lock()
	if state == "ONLINE" && d.State != "ONLINE" {
		d.ConnectedAt = time.Now()
	}
	if state != "ONLINE" {
		d.FastLaneOn = false
	} else {
		d.FastLaneOn = fastLane
	}
	d.State = state
	if hubName != "" {
		d.HubName = hubName
	}
	if hubAddr != "" {
		d.HubAddr = hubAddr
	}
	d.mu.Unlock()
	d.Render()
}

func (d *ConsoleDashboard) InitRegions(targets []TokenTarget) {
	d.mu.Lock()
	if d.Regions == nil {
		d.Regions = make(map[string]*RegionStatus)
	}
	d.MultiRegion = len(targets) > 1
	d.RegionOrder = nil
	for _, t := range targets {
		host, _, err := net.SplitHostPort(t.ControlAddr)
		if err != nil {
			host = t.ControlAddr
		}
		d.RegionOrder = append(d.RegionOrder, t.Code)
		d.Regions[t.Code] = &RegionStatus{
			Code:        t.Code,
			Name:        t.Label,
			ControlAddr: t.ControlAddr,
			PublicIP:    strings.TrimSpace(host),
			State:       "CONNECTING",
		}
	}
	if d.MultiRegion {
		d.HubName = fmt.Sprintf("0 / %d Regional Hubs Online", len(targets))
	}
	d.mu.Unlock()
	d.Render()
}

func (d *ConsoleDashboard) GetRewriteIPs(regionCode string) ([]string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	var targetIP string
	if rs, ok := d.Regions[regionCode]; ok {
		targetIP = rs.PublicIP
	}
	if targetIP == "" {
		return nil, ""
	}

	var oldIPs []string
	seen := make(map[string]bool)
	addOld := func(ip string) {
		ip = strings.TrimSpace(ip)
		if ip == "" || ip == targetIP || seen[ip] {
			return
		}
		seen[ip] = true
		oldIPs = append(oldIPs, ip)
	}
	if d.BaseIP != "" {
		addOld(d.BaseIP)
	}
	if d.MultiRegion {
		for _, code := range d.RegionOrder {
			if rs := d.Regions[code]; rs != nil {
				addOld(rs.PublicIP)
			}
		}
	}
	return oldIPs, targetIP
}

func (d *ConsoleDashboard) UpdateRegionState(code, name, ctrlAddr, state string, fastLane bool) {
	d.mu.Lock()
	if d.Regions == nil {
		d.Regions = make(map[string]*RegionStatus)
	}
	rs, exists := d.Regions[code]
	if !exists {
		host, _, err := net.SplitHostPort(ctrlAddr)
		if err != nil {
			host = ctrlAddr
		}
		rs = &RegionStatus{Code: code, Name: name, ControlAddr: ctrlAddr, PublicIP: strings.TrimSpace(host)}
		d.Regions[code] = rs
		d.RegionOrder = append(d.RegionOrder, code)
	}
	if name != "" {
		rs.Name = name
	}
	if ctrlAddr != "" {
		rs.ControlAddr = ctrlAddr
		if rs.PublicIP == "" {
			if host, _, err := net.SplitHostPort(ctrlAddr); err == nil {
				rs.PublicIP = host
			}
		}
	}
	if state == "ONLINE" && rs.State != "ONLINE" {
		rs.ConnectedAt = time.Now()
	}
	if state != "ONLINE" {
		rs.FastLaneOn = false
	} else {
		rs.FastLaneOn = fastLane
	}
	rs.State = state

	if d.MultiRegion {
		onlineCount := 0
		alreadyCount := 0
		connectingCount := 0
		anyFast := false
		for _, r := range d.Regions {
			switch r.State {
			case "ONLINE":
				onlineCount++
				if d.ConnectedAt.IsZero() {
					d.ConnectedAt = r.ConnectedAt
				}
			case "ALREADY_ACTIVE":
				alreadyCount++
			case "CONNECTING":
				connectingCount++
			}
			if r.FastLaneOn {
				anyFast = true
			}
		}
		if onlineCount > 0 {
			d.State = "ONLINE"
		} else if len(d.Regions) > 0 && alreadyCount == len(d.Regions) {
			d.State = "ALREADY_ACTIVE"
		} else if connectingCount > 0 {
			d.State = "CONNECTING"
		} else {
			d.State = "OFFLINE"
		}
		d.FastLaneOn = anyFast
		d.HubName = fmt.Sprintf("%d / %d Regional Hubs Online", onlineCount, len(d.Regions))
		d.HubAddr = ""
	}
	d.mu.Unlock()
	d.Render()
}

func (d *ConsoleDashboard) SetRegionFastLane(code string, active bool) {
	d.mu.Lock()
	if rs, ok := d.Regions[code]; ok {
		rs.FastLaneOn = active
	}
	if !d.MultiRegion {
		d.FastLaneOn = active
	} else {
		anyFast := false
		for _, r := range d.Regions {
			if r.FastLaneOn {
				anyFast = true
			}
		}
		d.FastLaneOn = anyFast
	}
	d.mu.Unlock()
	d.Render()
}

func (d *ConsoleDashboard) UpdateHandshakeTunnels(regionCode string, hs ServerHandshakeResp) {
	d.mu.Lock()
	host := d.LocalHost
	if host == "" {
		host = "127.0.0.1"
	}
	defaultLocal := d.LocalTCP

	pubIP := strings.TrimSpace(hs.PublicIP)
	if pubIP == "" {
		if rs, ok := d.Regions[regionCode]; ok && rs.PublicIP != "" {
			pubIP = rs.PublicIP
		} else if h, _, err := net.SplitHostPort(d.HubAddr); err == nil {
			pubIP = h
		}
	}
	if rs, ok := d.Regions[regionCode]; ok && pubIP != "" {
		rs.PublicIP = pubIP
	}

	var list []TunnelDisplay
	if hs.TCPPort > 0 {
		localAddr := defaultLocal
		if hs.LocalTCP > 0 {
			localAddr = net.JoinHostPort(host, fmt.Sprintf("%d", hs.LocalTCP))
		}
		pName := hs.PrimaryName
		if pName == "" {
			pName = "Server #1"
		}
		list = append(list, TunnelDisplay{
			Slot:       1,
			RegionCode: regionCode,
			PublicIP:   pubIP,
			Name:       pName,
			ServerType: hs.ServerType,
			PublicPort: hs.TCPPort,
			LocalAddr:  localAddr,
			UDPStart:   hs.UDPStart,
			UDPEnd:     hs.UDPEnd,
			Disabled:   hs.PrimaryDisabled,
		})
	}
	for _, et := range hs.ExtraTunnels {
		if et.TCPPort <= 0 {
			continue
		}
		lPort := et.LocalTCP
		if lPort <= 0 {
			lPort = 19132 + ((et.Slot - 1) * 2)
		}
		eName := et.Name
		if eName == "" {
			eName = fmt.Sprintf("Server #%d", et.Slot)
		}
		list = append(list, TunnelDisplay{
			Slot:       et.Slot,
			RegionCode: regionCode,
			PublicIP:   pubIP,
			Name:       eName,
			ServerType: et.ServerType,
			PublicPort: et.TCPPort,
			LocalAddr:  net.JoinHostPort(host, fmt.Sprintf("%d", lPort)),
			UDPStart:   et.UDPStart,
			UDPEnd:     et.UDPEnd,
			Disabled:   et.Disabled,
		})
	}

	if d.MultiRegion {
		if rs, ok := d.Regions[regionCode]; ok {
			rs.Tunnels = list
		}
	} else {
		d.Tunnels = list
	}
	d.mu.Unlock()
	d.probeLocalServers()
	d.Render()
}

func (d *ConsoleDashboard) SetAlreadyActive(hubName, hubAddr, reason string) {
	d.mu.Lock()
	d.State = "ALREADY_ACTIVE"
	d.FastLaneOn = false
	if hubName != "" {
		d.HubName = hubName
	}
	if hubAddr != "" {
		d.HubAddr = hubAddr
	}
	d.AlreadyMsg = reason
	d.mu.Unlock()
	d.Render()
}

func (d *ConsoleDashboard) SetFastLane(active bool) {
	d.mu.Lock()
	d.FastLaneOn = active
	d.mu.Unlock()
	d.Render()
}

func (d *ConsoleDashboard) SetClaimMode(code string, nodes []RegionNode) {
	var links []string
	claimURL := "https://bedrocknode.net/?claim=" + url.QueryEscape(code)
	for i, n := range nodes {
		if n.WebURL != "" {
			u := fmt.Sprintf("%s/?claim=%s", strings.TrimRight(n.WebURL, "/"), url.QueryEscape(code))
			if i == 0 {
				claimURL = u
			}
			links = append(links, fmt.Sprintf("%-30s %s", n.Name+":", u))
		}
	}
	d.mu.Lock()
	d.State = "CLAIM"
	d.ClaimCode = code
	d.ClaimLinks = links
	d.mu.Unlock()
	emitJSONEvent("claim_required", map[string]any{
		"claim_code": code,
		"claim_url":  claimURL,
	})
	if d.Headless && !jsonMode {
		fmt.Printf("[%s] ACTION REQUIRED — Claim Code: %s | Link: %s\n", time.Now().Format("15:04:05"), code, claimURL)
	}
	d.Render()
}

func (d *ConsoleDashboard) Logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	appendRollingLog(msg)
	msg = strings.TrimPrefix(msg, "[Bedrock Node Tunnel] ")
	msg = strings.TrimPrefix(msg, "[Tunnel Client] ")

	d.mu.Lock()
	if msg == d.lastRawLog {
		d.mu.Unlock()
		return
	}
	d.lastRawLog = msg

	line := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), msg)
	d.Logs = append(d.Logs, line)
	if len(d.Logs) > maxLogLines {
		d.Logs = d.Logs[len(d.Logs)-maxLogLines:]
	}
	headless := d.Headless
	d.mu.Unlock()

	if headless && !jsonMode {
		fmt.Println(line)
	}
	d.Render()
}

func checkTCPPortUp(addr string) bool {
	if addr == "" {
		return false
	}
	conn, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (d *ConsoleDashboard) probeLocalServers() bool {
	d.mu.Lock()
	primaryTarget := d.LocalTCP
	prevPrimary := d.ServerUp
	multi := d.MultiRegion
	var addrs []string
	seen := make(map[string]bool)
	addAddr := func(a string) {
		if a != "" && !seen[a] {
			seen[a] = true
			addrs = append(addrs, a)
		}
	}
	addAddr(primaryTarget)
	if multi {
		for _, rs := range d.Regions {
			for _, tn := range rs.Tunnels {
				addAddr(tn.LocalAddr)
			}
		}
	} else {
		for _, tn := range d.Tunnels {
			addAddr(tn.LocalAddr)
		}
	}
	d.mu.Unlock()

	results := make(map[string]bool, len(addrs))
	for _, a := range addrs {
		results[a] = checkTCPPortUp(a)
	}

	changed := false
	d.mu.Lock()
	if up, ok := results[primaryTarget]; ok && up != prevPrimary {
		d.ServerUp = up
		changed = true
	}
	if multi {
		for _, rs := range d.Regions {
			for i := range rs.Tunnels {
				if up, ok := results[rs.Tunnels[i].LocalAddr]; ok && up != rs.Tunnels[i].Up {
					rs.Tunnels[i].Up = up
					changed = true
				}
			}
		}
	} else {
		for i := range d.Tunnels {
			if up, ok := results[d.Tunnels[i].LocalAddr]; ok && up != d.Tunnels[i].Up {
				d.Tunnels[i].Up = up
				changed = true
			}
		}
	}
	d.mu.Unlock()
	return changed
}

func (d *ConsoleDashboard) backgroundLoop() {
	ticker := time.NewTicker(1 * time.Second)
	ticks := 0
	for range ticker.C {
		d.mu.Lock()
		state := d.State
		d.mu.Unlock()

		if state == "ALREADY_ACTIVE" || state == "CLAIM" {
			continue
		}

		ticks++
		statusChanged := false
		if ticks%3 == 1 {
			statusChanged = d.probeLocalServers()
		}

		if state == "ONLINE" || statusChanged {
			d.Render()
		}
	}
}

func runeDisplayWidth(r rune) int {
	if r >= 0x1F300 || r == 0x26A1 {
		return 2
	}
	return 1
}

func stringDisplayWidth(s string) int {
	clean := ansiRegex.ReplaceAllString(s, "")
	w := 0
	for _, r := range clean {
		w += runeDisplayWidth(r)
	}
	return w
}

func padBoxLine(content string, width int) string {
	visW := stringDisplayWidth(content)
	if visW > width {
		clean := ansiRegex.ReplaceAllString(content, "")
		var trimmed strings.Builder
		curW := 0
		for _, r := range clean {
			rw := runeDisplayWidth(r)
			if curW+rw > width-3 {
				break
			}
			trimmed.WriteRune(r)
			curW += rw
		}
		content = trimmed.String() + "..."
		visW = curW + 3
	}
	pad := width - visW
	if pad < 0 {
		pad = 0
	}
	return "  " + cGray + "\u2502" + cReset + content + strings.Repeat(" ", pad) + cGray + "\u2502" + cReset + "\n"
}

func formatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func (d *ConsoleDashboard) ReportUDPRefused(regionCode string, targetPort int) {
	hits := d.UDPRefused.Add(1)
	now := time.Now()
	shouldLog := false
	d.mu.Lock()
	d.UDPRefusedPort = targetPort
	d.UDPRefusedAt = now
	if now.Sub(d.lastUDPRefusedLog) >= 15*time.Second || d.lastUDPRefusedPort != targetPort {
		d.lastUDPRefusedLog = now
		d.lastUDPRefusedPort = targetPort
		shouldLog = true
	}
	d.mu.Unlock()
	if shouldLog {
		d.Logf("[%s] WARN: Local UDP :%d refused (%d hits) — check BDS server-udp-ports / Docker map", regionCode, targetPort, hits)
	}
}

func (d *ConsoleDashboard) ClearUDPRefused(targetPort int) {
	d.mu.Lock()
	if d.UDPRefusedPort == targetPort {
		d.UDPRefusedPort = 0
		d.UDPRefusedAt = time.Time{}
	}
	d.mu.Unlock()
}

func (d *ConsoleDashboard) BuildFrame(footer string) string {
	d.mu.Lock()
	defer d.mu.Unlock()

	const boxW = 92
	borderTop := "  " + cGray + "\u256d" + strings.Repeat("\u2500", boxW) + "\u256e" + cReset + "\n"
	borderMid := "  " + cGray + "\u251c" + strings.Repeat("\u2500", boxW) + "\u2524" + cReset + "\n"
	borderBot := "  " + cGray + "\u2570" + strings.Repeat("\u2500", boxW) + "\u256f" + cReset + "\n"

	var b strings.Builder
	b.WriteString("\033[H")

	b.WriteString(borderTop)
	titleLeft := fmt.Sprintf("   ⚡ BEDROCK NODE TUNNEL %-8s", version)
	titleRight := "https://bedrocknode.net   "
	spaceBetween := boxW - stringDisplayWidth(titleLeft) - stringDisplayWidth(titleRight)
	if spaceBetween < 1 {
		spaceBetween = 1
	}
	b.WriteString(padBoxLine(cBold+cWhite+titleLeft+strings.Repeat(" ", spaceBetween)+cCyan+titleRight+cReset, boxW))
	b.WriteString(borderMid)

	upStr := "--"
	if d.State == "ONLINE" && !d.ConnectedAt.IsZero() {
		up := time.Since(d.ConnectedAt).Round(time.Second)
		upStr = fmt.Sprintf("%02dh %02dm %02ds", int(up.Hours()), int(up.Minutes())%60, int(up.Seconds())%60)
	}

	if d.MultiRegion && len(d.RegionOrder) > 0 {
		onlineCount := 0
		for _, code := range d.RegionOrder {
			if rs := d.Regions[code]; rs != nil && rs.State == "ONLINE" {
				onlineCount++
			}
		}
		var clusterBadge string
		switch d.State {
		case "ONLINE":
			clusterBadge = fmt.Sprintf("%s● %d / %d HUBS ONLINE%s  (Uptime: %s)", cGreen+cBold, onlineCount, len(d.RegionOrder), cReset, upStr)
		case "ALREADY_ACTIVE":
			clusterBadge = cYellow + cBold + "● ALREADY RUNNING (Active Elsewhere)" + cReset
		case "CONNECTING":
			clusterBadge = fmt.Sprintf("%s◐ CONNECTING TO %d REGIONAL HUBS...%s", cYellow+cBold, len(d.RegionOrder), cReset)
		default:
			clusterBadge = cRed + cBold + "● ALL HUBS OFFLINE (Reconnecting...)" + cReset
		}
		b.WriteString(padBoxLine(fmt.Sprintf("   %-15s :  %s", "CLUSTER STATUS", clusterBadge), boxW))
	} else {
		var statusBadge string
		switch d.State {
		case "ONLINE":
			statusBadge = fmt.Sprintf("%s● ONLINE%s  (Uptime: %s)", cGreen+cBold, cReset, upStr)
		case "ALREADY_ACTIVE":
			statusBadge = cYellow + cBold + "● ALREADY RUNNING (Active Elsewhere)" + cReset
		case "CLAIM":
			statusBadge = cYellow + cBold + "◐ ACTION REQUIRED — CLAIM YOUR TUNNEL IN BROWSER" + cReset
		case "CONNECTING":
			statusBadge = cYellow + cBold + "◐ CONNECTING..." + cReset
		default:
			statusBadge = cRed + cBold + "● OFFLINE (Reconnecting...)" + cReset
		}
		hubDisplay := d.HubName
		if d.HubAddr != "" && !strings.Contains(hubDisplay, d.HubAddr) {
			hubDisplay = fmt.Sprintf("%s (%s)", d.HubName, d.HubAddr)
		}
		b.WriteString(padBoxLine(fmt.Sprintf("   %-15s :  %s", "TUNNEL STATUS", statusBadge), boxW))
		b.WriteString(padBoxLine(fmt.Sprintf("   %-15s :  %s%s%s", "REGIONAL HUB", cWhite, hubDisplay, cReset), boxW))
	}

	if d.State != "CLAIM" && d.State != "ALREADY_ACTIVE" {
		inStr := formatBytes(d.BytesIn.Load())
		outStr := formatBytes(d.BytesOut.Load())
		activePlayers := d.ActiveUDP.Load()
		b.WriteString(padBoxLine(fmt.Sprintf("   %-15s :  ↓ %-10s In  |  ↑ %-10s Out  |  %d Active UDP Streams", "LIVE TRAFFIC", inStr, outStr, activePlayers), boxW))
	}
	if d.LatestVersion != "" {
		updateLine := fmt.Sprintf("Update %s available at https://bedrocknode.net", d.LatestVersion)
		b.WriteString(padBoxLine(fmt.Sprintf("   %-15s :  %s%s%s", "UPDATE NOTICE", cYellow+cBold, updateLine, cReset), boxW))
	}
	if d.UDPRefusedPort > 0 && time.Since(d.UDPRefusedAt) < 90*time.Second {
		warnLine := fmt.Sprintf("Local UDP :%d refused (%d hits) — check BDS UDP ports / Docker", d.UDPRefusedPort, d.UDPRefused.Load())
		b.WriteString(padBoxLine(fmt.Sprintf("   %-15s :  %s%s%s", "UDP WARNING", cRed+cBold, warnLine, cReset), boxW))
	}
	b.WriteString(borderMid)

	switch d.State {
	case "CLAIM":
		b.WriteString(padBoxLine(fmt.Sprintf("   CLAIM CODE      :  %s%s%s", cYellow+cBold, d.ClaimCode, cReset), boxW))
		b.WriteString(padBoxLine("   Open your closest regional dashboard to link this tunnel:", boxW))
		for _, link := range d.ClaimLinks {
			b.WriteString(padBoxLine("   "+cCyan+link+cReset, boxW))
		}

	case "ALREADY_ACTIVE":
		noticeLine := d.AlreadyMsg
		if noticeLine == "" {
			noticeLine = "You already have your Bedrock Node running on another machine"
		}
		b.WriteString(padBoxLine(fmt.Sprintf("   %s%-15s :  %s%s", cYellow+cBold, "NOTICE", noticeLine, cReset), boxW))
		b.WriteString(padBoxLine("                      (or in another open tunnel window).", boxW))
		b.WriteString(padBoxLine(fmt.Sprintf("   %s%-15s :  Close the other tunnel to switch it here, or%s", cWhite, "ACTION", cReset), boxW))
		b.WriteString(padBoxLine(fmt.Sprintf("   %s                   close this window. Standing by quietly...%s", cWhite, cReset), boxW))

	default:
		type tunnelEntry struct {
			RegionCode  string
			RegionState string
			FastLaneOn  bool
			PublicIP    string
			Tunnel      TunnelDisplay
		}
		type serverGroup struct {
			Name       string
			ServerType string
			LocalAddr  string
			Up         bool
			Entries    []tunnelEntry
		}

		var groupOrder []string
		groups := make(map[string]*serverGroup)
		var pendingRegions []*RegionStatus

		addEntry := func(e tunnelEntry) {
			key := e.Tunnel.LocalAddr
			if key == "" {
				key = fmt.Sprintf("slot-%d", e.Tunnel.Slot)
			}
			g, ok := groups[key]
			if !ok {
				g = &serverGroup{
					Name:       e.Tunnel.Name,
					ServerType: e.Tunnel.ServerType,
					LocalAddr:  e.Tunnel.LocalAddr,
					Up:         e.Tunnel.Up,
				}
				groups[key] = g
				groupOrder = append(groupOrder, key)
			} else {
				if e.Tunnel.Up {
					g.Up = true
				}
			}
			g.Entries = append(g.Entries, e)
		}

		if d.MultiRegion && len(d.RegionOrder) > 0 {
			for _, code := range d.RegionOrder {
				rs := d.Regions[code]
				if rs == nil {
					continue
				}
				if len(rs.Tunnels) == 0 {
					pendingRegions = append(pendingRegions, rs)
					continue
				}
				for _, tn := range rs.Tunnels {
					ip := tn.PublicIP
					if ip == "" {
						ip = rs.PublicIP
					}
					addEntry(tunnelEntry{
						RegionCode:  rs.Code,
						RegionState: rs.State,
						FastLaneOn:  rs.FastLaneOn,
						PublicIP:    ip,
						Tunnel:      tn,
					})
				}
			}
		} else if len(d.Tunnels) > 0 {
			for _, tn := range d.Tunnels {
				code := tn.RegionCode
				if code == "" {
					code = "HUB"
				}
				ip := tn.PublicIP
				if ip == "" {
					if h, _, err := net.SplitHostPort(d.HubAddr); err == nil {
						ip = h
					}
				}
				addEntry(tunnelEntry{
					RegionCode:  code,
					RegionState: d.State,
					FastLaneOn:  d.FastLaneOn,
					PublicIP:    ip,
					Tunnel:      tn,
				})
			}
		}

		formatHubState := func(state string, fastLane, paused bool) string {
			if paused {
				return cYellow + "■ PAUSED" + cReset + "   " + cGray + "(Dashboard)" + cReset
			}
			switch state {
			case "ONLINE":
				if fastLane {
					return cGreen + cBold + "● ONLINE" + cReset + "   " + cGreen + "Fast-Lane UDP" + cReset
				}
				return cGreen + cBold + "● ONLINE" + cReset + "   " + cCyan + "Yamux Tunnel" + cReset
			case "ALREADY_ACTIVE":
				return cYellow + cBold + "● ACTIVE ELSEWHERE" + cReset
			case "AUTH_ERROR":
				return cRed + cBold + "● INVALID TOKEN" + cReset
			case "CONNECTING":
				return cYellow + "◐ CONNECTING..." + cReset
			default:
				return cRed + "● OFFLINE" + cReset + "  " + cGray + "(Reconnecting)" + cReset
			}
		}

		if len(groupOrder) > 0 {
			b.WriteString(padBoxLine(cBold+"   OWNED SERVERS & REGIONAL TUNNELS"+cReset, boxW))
			for _, gk := range groupOrder {
				g := groups[gk]
				srvBadge := cRed + cBold + "● UNREACHABLE" + cReset
				if g.Up {
					srvBadge = cGreen + cBold + "● RUNNING" + cReset
				}
				typeTag := "BDS"
				if strings.EqualFold(g.ServerType, "geyser") {
					typeTag = "Geyser"
				}
				b.WriteString(padBoxLine(fmt.Sprintf("   ▸ %s%s%s %s[%s]%s   %s  %s(%s)%s",
					cBold+cWhite, g.Name, cReset, cCyan, typeTag, cReset, srvBadge, cGray, g.LocalAddr, cReset), boxW))
				if !g.Up && g.LocalAddr != "" {
					b.WriteString(padBoxLine(fmt.Sprintf("     %s⚠  Local TCP %s not responding — start server or check port%s",
						cYellow, g.LocalAddr, cReset), boxW))
				}

				for _, e := range g.Entries {
					addrStr := fmt.Sprintf("%s:%d", e.PublicIP, e.Tunnel.PublicPort)
					udpStr := fmt.Sprintf("%d-%d", e.Tunnel.UDPStart, e.Tunnel.UDPEnd)
					if e.Tunnel.UDPStart == e.Tunnel.UDPEnd {
						udpStr = fmt.Sprintf("%d", e.Tunnel.UDPStart)
					}
					stStr := formatHubState(e.RegionState, e.FastLaneOn, e.Tunnel.Disabled)
					b.WriteString(padBoxLine(fmt.Sprintf("     %s%-4s%s %-21s UDP %-11s │ %s",
						cBold+cCyan, e.RegionCode, cReset, addrStr, udpStr, stStr), boxW))
				}
			}
		} else if !d.MultiRegion {
			serverBadge := cRed + "● NOT DETECTED" + cReset + fmt.Sprintf(" (Start server on %s)", d.LocalTCP)
			if d.ServerUp {
				serverBadge = cGreen + cBold + "● RUNNING" + cReset + fmt.Sprintf(" (%s)", d.LocalTCP)
			}
			b.WriteString(padBoxLine(fmt.Sprintf("   %-15s :  %s", "BEDROCK SERVER", serverBadge), boxW))
			fastLaneBadge := cYellow + "◐ Connecting UDP Fast-Lane..." + cReset
			if d.State != "ONLINE" {
				fastLaneBadge = cRed + "● Standby" + cReset
			} else if d.FastLaneOn {
				fastLaneBadge = cGreen + cBold + "● ACTIVE" + cReset + " (WebRTC Bypassed TCP)"
			}
			b.WriteString(padBoxLine(fmt.Sprintf("   %-15s :  %s", "UDP FAST-LANE", fastLaneBadge), boxW))
		}

		if len(pendingRegions) > 0 {
			if len(groupOrder) > 0 {
				b.WriteString(padBoxLine(cBold+"   PENDING / OFFLINE HUBS"+cReset, boxW))
			} else {
				b.WriteString(padBoxLine(cBold+"   REGIONAL HUB STATUS"+cReset, boxW))
			}
			for _, rs := range pendingRegions {
				stStr := formatHubState(rs.State, rs.FastLaneOn, false)
				b.WriteString(padBoxLine(fmt.Sprintf("     %s%-4s%s %-37s │ %s",
					cBold+cCyan, rs.Code, cReset, rs.ControlAddr, stStr), boxW))
			}
		}
	}

	b.WriteString(borderMid)
	b.WriteString(padBoxLine(cBold+"   RECENT ACTIVITY"+cReset, boxW))
	for i := 0; i < maxLogLines; i++ {
		if i < len(d.Logs) {
			b.WriteString(padBoxLine("   "+cGray+d.Logs[i]+cReset, boxW))
		} else {
			b.WriteString(padBoxLine("", boxW))
		}
	}
	b.WriteString(borderBot)
	if footer == "" {
		footer = "Keep this window open while hosting. Press Ctrl+C to stop the tunnel."
	}
	b.WriteString("   " + footer + "\033[J")
	return b.String()
}

func (d *ConsoleDashboard) Render() {
	if jsonMode {
		return
	}
	d.mu.Lock()
	headless := d.Headless
	d.mu.Unlock()
	if headless {
		return
	}
	_, _ = os.Stdout.WriteString(d.BuildFrame(""))
}

// ============================================================================
// LOCAL INSTANCE LOCK + LIVE "screen -r" STYLE ATTACH SERVER (127.0.0.1:47339)
// ============================================================================

func acquireLocalInstanceLock() net.Listener {
	ln, err := net.Listen("tcp", localLockAddr)
	if err != nil {
		return nil
	}
	return ln
}

func serveLocalAttachViewers(ln net.Listener) {
	const attachedFooter = "Attached to running background tunnel. Press Ctrl+C to detach (tunnel keeps running)."
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()

			sendFrame := func() error {
				frame := dash.BuildFrame(attachedFooter)
				_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
				return writeFramedPacket(c, []byte(frame))
			}

			if err := sendFrame(); err != nil {
				return
			}
			for range ticker.C {
				if err := sendFrame(); err != nil {
					return
				}
			}
		}(conn)
	}
}

func attachToRunningClient() bool {
	conn, err := net.DialTimeout("tcp", localLockAddr, 2*time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	interactive := isInteractiveTTY()
	if interactive {
		enableTerminalUI("Bedrock Node Tunnel " + version + " (Attached)")
		defer restoreTerminalUI()
	}

	doneCh := make(chan error, 1)
	go func() {
		for {
			frame, err := readFramedPacket(conn)
			if err != nil {
				doneCh <- err
				return
			}
			_, _ = os.Stdout.Write(frame)
		}
	}()

	select {
	case <-sigCh:
		_ = conn.Close()
		if interactive {
			restoreTerminalUI()
		}
		fmt.Println("Detached from Bedrock Node Tunnel (background tunnel is still running).")
		return true
	case <-doneCh:
		if interactive {
			restoreTerminalUI()
		}
		fmt.Println("Running Bedrock Node Tunnel session closed.")
		return true
	}
}

type RegionNode struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	WebURL      string `json:"webUrl"`
	ControlAddr string `json:"controlAddr"`
}

var defaultRegionNodes = []RegionNode{
	{
		Code:        "US",
		Name:        "North America (US East Hub)",
		WebURL:      "https://bedrocknode.net",
		ControlAddr: "51.222.142.179:7000",
	},
	{
		Code:        "CHI",
		Name:        "North America Midwest (Chicago Hub)",
		WebURL:      "https://chicago.bedrocknode.net",
		ControlAddr: "45.63.71.52:7000",
	},
	{
		Code:        "TX",
		Name:        "North America (US Texas Hub)",
		WebURL:      "https://texas.bedrocknode.net",
		ControlAddr: "216.128.129.60:7000",
	},
	{
		Code:        "UK",
		Name:        "Europe (London UK Hub)",
		WebURL:      "https://uk.bedrocknode.net",
		ControlAddr: "104.238.173.37:7000",
	},
	{
		Code:        "BR",
		Name:        "South America (Brazil Hub)",
		WebURL:      "https://southa.bedrocknode.net",
		ControlAddr: "216.128.170.42:7000",
	},
	{
		Code:        "ASIA",
		Name:        "Asia-Pacific (Singapore Hub)",
		WebURL:      "https://asia.bedrocknode.net",
		ControlAddr: "45.32.121.108:7000",
	},
	{
		Code:        "OC",
		Name:        "Oceania (Sydney Hub)",
		WebURL:      "https://oceania.bedrocknode.net",
		ControlAddr: "139.180.162.173:7000",
	},
	{
		Code:        "CALI",
		Name:        "North America West (California Hub)",
		WebURL:      "https://cali.bedrocknode.net",
		ControlAddr: "40.160.235.99:7000",
	},
}

var (
	liveNodesMu      sync.RWMutex
	liveRegionNodes  []RegionNode
	liveNodesFetched time.Time
)

func controlAddrFromWebURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return ""
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	return net.JoinHostPort(host, "7000")
}

func mergeRegionNodes(primary, fallback []RegionNode) []RegionNode {
	var out []RegionNode
	seen := make(map[string]bool)
	add := func(n RegionNode) {
		if n.ControlAddr == "" && n.WebURL != "" {
			n.ControlAddr = controlAddrFromWebURL(n.WebURL)
		}
		if n.ControlAddr == "" || seen[n.ControlAddr] {
			return
		}
		seen[n.ControlAddr] = true
		out = append(out, n)
	}
	for _, n := range primary {
		add(n)
	}
	for _, n := range fallback {
		add(n)
	}
	return out
}

func fetchLiveNodes(forceRefresh bool) []RegionNode {
	liveNodesMu.RLock()
	cached := liveRegionNodes
	fresh := len(cached) > 0 && time.Since(liveNodesFetched) < 5*time.Minute
	liveNodesMu.RUnlock()

	if !forceRefresh && fresh {
		return mergeRegionNodes(cached, defaultRegionNodes)
	}

	client := &http.Client{Timeout: 2500 * time.Millisecond}
	if resp, err := client.Get("https://bedrocknode.net/api/nodes"); err == nil {
		if resp.StatusCode == http.StatusOK {
			var remote []RegionNode
			if json.NewDecoder(resp.Body).Decode(&remote) == nil && len(remote) > 0 {
				liveNodesMu.Lock()
				liveRegionNodes = remote
				liveNodesFetched = time.Now()
				liveNodesMu.Unlock()
				cached = remote
			}
		}
		resp.Body.Close()
	}

	return mergeRegionNodes(cached, defaultRegionNodes)
}

type rawPlayerKey struct {
	pubPort    uint16
	playerIP   [4]byte
	playerPort uint16
}

type candConn struct {
	label string
	conn  *net.UDPConn
}

type rawLocalSession struct {
	conns      []candConn
	winnerIdx  atomic.Int32
	lastActive atomic.Int64
}

func (s *rawLocalSession) Close() {
	for _, c := range s.conns {
		if c.conn != nil {
			_ = c.conn.Close()
		}
	}
}

type TokenTarget struct {
	ControlAddr string
	Token       string
	Label       string
	Code        string
}

func main() {
	var (
		nodeFlag        string
		nodesFlag       string
		controlAddr     string
		webUrl          string
		token           string
		localSignaling  string
		localUDPIP      string
		localUDPDefault int
		resetToken      bool
		showVersion     bool
		handshakeJSON   string
	)

	flag.StringVar(&nodeFlag, "node", "", "Region code (US, CHI, TX, CALI, UK, BR, ASIA, OC) or custom VPS domain/IP")
	flag.StringVar(&nodesFlag, "nodes", "", "Comma-separated regions to connect simultaneously (e.g. US,TX,UK or all)")
	flag.StringVar(&controlAddr, "control", "", "Bedrock Node Tunnel VPS control address (auto-detected across regions if empty)")
	flag.StringVar(&webUrl, "web", "https://bedrocknode.net", "Bedrock Node Tunnel Web Dashboard URL")
	flag.StringVar(&token, "token", "", "Tunnel token (leave empty for automatic browser claim)")
	flag.StringVar(&localSignaling, "local-http", "127.0.0.1:19132", "Local Bedrock TCP target on Home PC")
	flag.StringVar(&localUDPIP, "local-udp-ip", "", "Local LAN IP for Bedrock UDP (auto-detected if empty)")
	flag.IntVar(&localUDPDefault, "local-udp-port", 47334, "Fallback local UDP port on Home PC")
	var baseIPFlag string
	flag.StringVar(&baseIPFlag, "base-ip", "", "Optional primary IP to rewrite in signaling (auto-detected across hubs if empty)")
	flag.BoolVar(&resetToken, "reset-token", false, "Delete the saved tunnel token and claim a new one")
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
	var runDoctor bool
	var checkBDS string
	flag.BoolVar(&runDoctor, "doctor", false, "Run diagnostics and export redacted bedrocknode-doctor.txt")
	flag.StringVar(&checkBDS, "check-bds", "", "Inspect a Bedrock server.properties file for NetherNet issues (or 'auto')")
	var doctorOut string
	flag.StringVar(&doctorOut, "doctor-out", "", "Output file path for -doctor report (defaults to bedrocknode-doctor-<port>.txt)")
	flag.BoolVar(&jsonMode, "json", false, "Output machine-readable JSON events to stdout (for CraftDroid / GUIs)")
	flag.StringVar(&handshakeJSON, "handshake-json", "", "Optional JSON config payload (token, node, local_http, local_udp_port)")
	flag.Parse()

	if showVersion {
		fmt.Println(version)
		return
	}
	if runDoctor {
		os.Exit(runDoctorCLI(webUrl, localSignaling, checkBDS, doctorOut))
	}
	if checkBDS != "" {
		os.Exit(runBDSCheckCLI(checkBDS, localSignaling))
	}

	explicitFlags := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		explicitFlags[f.Name] = true
	})

	if handshakeJSON != "" {
		jsonMode = true
		var cfg struct {
			Token        string `json:"token"`
			Node         string `json:"node"`
			Control      string `json:"control"`
			Web          string `json:"web"`
			LocalHTTP    string `json:"local_http"`
			LocalUDPIP   string `json:"local_udp_ip"`
			LocalUDPPort int    `json:"local_udp_port"`
		}
		if err := json.Unmarshal([]byte(handshakeJSON), &cfg); err == nil {
			if cfg.Token != "" {
				token = cfg.Token
			}
			if cfg.Node != "" {
				nodeFlag = cfg.Node
			}
			if cfg.Control != "" {
				controlAddr = cfg.Control
				explicitFlags["control"] = true
			}
			if cfg.Web != "" {
				webUrl = cfg.Web
				explicitFlags["web"] = true
			}
			if cfg.LocalHTTP != "" {
				localSignaling = cfg.LocalHTTP
			}
			if cfg.LocalUDPIP != "" {
				localUDPIP = cfg.LocalUDPIP
			}
			if cfg.LocalUDPPort > 0 {
				localUDPDefault = cfg.LocalUDPPort
			}
		}
	}

	token = strings.TrimSpace(token)
	if token != "" && !isValidToken(token) {
		log.Fatalf("[Bedrock Node Tunnel] Invalid -token value: must be 1-%d printable ASCII characters without spaces", maxTokenLength)
	}
	if resetToken {
		clearSavedTokens()
	}

	cleanWebURL, err := validateWebURL(webUrl)
	if err != nil {
		log.Fatalf("[Bedrock Node Tunnel] Invalid web URL: %v", err)
	}

	pollWebOverride := ""

	if nodeFlag != "" {
		n := resolveNodeInput(nodeFlag)
		if !explicitFlags["control"] {
			controlAddr = n.ControlAddr
		}
		if !explicitFlags["web"] && n.WebURL != "" {
			cleanWebURL = n.WebURL
		}
		pollWebOverride = cleanWebURL
		_ = saveNodeAddr(controlAddr)
	} else if explicitFlags["control"] && !explicitFlags["web"] {
		n := resolveNodeInput(controlAddr)
		controlAddr = n.ControlAddr
		if n.WebURL != "" {
			cleanWebURL = n.WebURL
		}
		pollWebOverride = cleanWebURL
		_ = saveNodeAddr(controlAddr)
	} else if explicitFlags["web"] && !explicitFlags["control"] {
		n := resolveNodeInput(cleanWebURL)
		controlAddr = n.ControlAddr
		pollWebOverride = cleanWebURL
		_ = saveNodeAddr(controlAddr)
	} else if explicitFlags["web"] && explicitFlags["control"] {
		pollWebOverride = cleanWebURL
		_ = saveNodeAddr(controlAddr)
	}

	// Check if another instance/service is already running on this PC BEFORE taking over the screen
	lockLn := acquireLocalInstanceLock()
	if lockLn == nil {
		if !jsonMode && !resetToken && attachToRunningClient() {
			return
		}
		if localUDPIP == "" {
			localUDPIP = detectOutboundLANIP()
		}
		dash.Init(localSignaling, localUDPIP, cleanWebURL)
		savedHub := loadSavedNodeAddr()
		hubInfo := resolveNodeInput(savedHub)
		dash.SetAlreadyActive(hubInfo.Name, savedHub, "Bedrock Node Tunnel is already open on this PC")
		dash.Logf("Another Bedrock Node Tunnel window is already running on this PC.")
		for {
			time.Sleep(5 * time.Second)
			if lockLn = acquireLocalInstanceLock(); lockLn != nil {
				dash.Logf("Previous local window closed — starting tunnel now...")
				break
			}
		}
	} else {
		if localUDPIP == "" {
			localUDPIP = detectOutboundLANIP()
		}
		dash.Init(localSignaling, localUDPIP, cleanWebURL)
	}
	defer func() {
		if lockLn != nil {
			_ = lockLn.Close()
		}
		if !jsonMode && !dash.Headless {
			restoreTerminalUI()
		}
	}()

	// Restore terminal cleanly on Ctrl+C / SIGTERM
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		if lockLn != nil {
			_ = lockLn.Close()
		}
		if !jsonMode && !dash.Headless {
			restoreTerminalUI()
		}
		os.Exit(0)
	}()

	go serveLocalAttachViewers(lockLn)

	if baseIPFlag != "" {
		dash.mu.Lock()
		dash.BaseIP = strings.TrimSpace(baseIPFlag)
		dash.mu.Unlock()
	}

	dash.Logf("Starting Bedrock Node Tunnel %s (Local UDP IP: %s)", version, localUDPIP)

	// Multi-region mode: either via multi-line bedrocknode-token.txt or -nodes flag
	if targets := resolveMultiRegionTargets(nodesFlag, token); len(targets) > 1 {
		dash.InitRegions(targets)
		dash.Logf("Multi-Region Mode: connecting to %d hubs simultaneously...", len(targets))
		runMultiRegionClients(targets, localSignaling, localUDPIP, localUDPDefault)
		return
	}

	runClient(controlAddr, pollWebOverride, token, localSignaling, localUDPIP, localUDPDefault)
}

func resolveMultiRegionTargets(nodesFlag, flagToken string) []TokenTarget {
	// 1. Check multi-line token file (e.g. one "US|bnode_xxx" per line)
	if flagToken == "" {
		if multi := loadSavedMultiTokens(); len(multi) > 1 {
			return multi
		}
	}
	// 2. Check explicit -nodes flag (e.g. -nodes US,TX,UK or -nodes all)
	nodesFlag = strings.TrimSpace(nodesFlag)
	if nodesFlag == "" {
		return nil
	}
	tok := flagToken
	if tok == "" {
		saved, _ := loadSavedToken()
		_, tok = splitOptionalNodeToken(saved)
	}
	if !isValidToken(tok) {
		return nil
	}

	var targets []TokenTarget
	seen := make(map[string]bool)
	if strings.EqualFold(nodesFlag, "all") {
		for _, n := range getActiveNodeList("", "") {
			if seen[n.ControlAddr] {
				continue
			}
			seen[n.ControlAddr] = true
			targets = append(targets, TokenTarget{
				ControlAddr: n.ControlAddr,
				Token:       tok,
				Label:       n.Name,
				Code:        n.Code,
			})
		}
		return targets
	}
	for _, part := range strings.Split(nodesFlag, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n := resolveNodeInput(part)
		if n.ControlAddr == "" || seen[n.ControlAddr] {
			continue
		}
		seen[n.ControlAddr] = true
		targets = append(targets, TokenTarget{
			ControlAddr: n.ControlAddr,
			Token:       tok,
			Label:       n.Name,
			Code:        n.Code,
		})
	}
	return targets
}

func loadSavedMultiTokens() []TokenTarget {
	var paths []string
	if dir := exeDirectory(); dir != "" {
		paths = append(paths, filepath.Join(dir, tokenSaveFile), filepath.Join(dir, "stoner-nodes.txt"))
	}
	paths = append(paths, tokenSaveFile, "stoner-nodes.txt")
	if configDir, err := os.UserConfigDir(); err == nil && configDir != "" {
		paths = append(paths, filepath.Join(configDir, "bedrocknode-tunnel", tokenSaveFile))
	} else if homeDir, err := os.UserHomeDir(); err == nil && homeDir != "" {
		paths = append(paths, filepath.Join(homeDir, ".config", "bedrocknode-tunnel", tokenSaveFile))
	}

	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var targets []TokenTarget
		seen := make(map[string]bool)
		for _, rawLine := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			ctrl, tok := splitOptionalNodeToken(line)
			if ctrl == "" || !isValidToken(tok) || strings.Contains(strings.ToUpper(tok), "PASTE_") || seen[ctrl] {
				continue
			}
			seen[ctrl] = true
			info := resolveNodeInput(ctrl)
			code := info.Code
			if code == "CUSTOM" && strings.Contains(line, "|") {
				prefix := strings.ToUpper(strings.TrimSpace(strings.SplitN(line, "|", 2)[0]))
				if prefix != "" && len(prefix) <= 8 {
					code = prefix
				}
			}
			targets = append(targets, TokenTarget{
				ControlAddr: ctrl,
				Token:       tok,
				Label:       info.Name,
				Code:        code,
			})
		}
		if len(targets) > 1 {
			dash.Logf("Loaded %d regional tokens from %s", len(targets), p)
			return targets
		}
	}
	return nil
}

func resolveNodeInput(input string) RegionNode {
	clean := strings.TrimSpace(input)
	if clean == "" {
		return RegionNode{Code: "AUTO", Name: "Auto-Detecting Closest Hub"}
	}
	upper := strings.ToUpper(clean)

	switch upper {
	case "CHICAGO", "MIDWEST", "US-MIDWEST", "IL":
		upper = "CHI"
	case "DALLAS", "TEXAS", "US-CENTRAL", "US-SOUTH":
		upper = "TX"
	case "CALIFORNIA", "CALI", "WEST", "US-WEST", "USW", "PALOALTO":
		upper = "CALI"
	case "LONDON", "EU", "EUROPE", "GB":
		upper = "UK"
	case "BRAZIL", "SA", "SOUTHA":
		upper = "BR"
	case "SG", "SINGAPORE", "AP":
		upper = "ASIA"
	case "OCEANIA", "SYDNEY", "AU", "AUS", "NZ":
		upper = "OC"
	case "USEAST", "US-EAST", "MONTREAL", "MTRL":
		upper = "US"
	}

	for _, n := range fetchLiveNodes(false) {
		hostOnly := strings.TrimPrefix(strings.TrimPrefix(n.WebURL, "https://"), "http://")
		ipOnly := strings.TrimSuffix(n.ControlAddr, ":7000")
		if strings.EqualFold(upper, n.Code) || strings.EqualFold(clean, n.WebURL) || strings.EqualFold(clean, n.ControlAddr) ||
			strings.EqualFold(clean, hostOnly) || strings.EqualFold(clean, ipOnly) {
			return n
		}
	}

	clean = strings.TrimPrefix(clean, "https://")
	clean = strings.TrimPrefix(clean, "http://")
	clean = strings.TrimRight(clean, "/")

	host := clean
	ctrl := clean
	if strings.Contains(clean, ":") {
		h, p, err := net.SplitHostPort(clean)
		if err == nil {
			host = h
			if p == "8080" || p == "443" || p == "80" {
				ctrl = net.JoinHostPort(h, "7000")
			} else {
				ctrl = clean
			}
		}
	} else {
		ctrl = net.JoinHostPort(clean, "7000")
	}

	scheme := "https://"
	if net.ParseIP(host) != nil {
		scheme = "http://"
		return RegionNode{
			Code:        "CUSTOM",
			Name:        "Custom Node (" + host + ")",
			WebURL:      scheme + net.JoinHostPort(host, "8080"),
			ControlAddr: ctrl,
		}
	}

	return RegionNode{
		Code:        "CUSTOM",
		Name:        "Custom Node (" + host + ")",
		WebURL:      scheme + host,
		ControlAddr: ctrl,
	}
}

func getActiveNodeList(customControl, customWeb string) []RegionNode {
	if customControl != "" || customWeb != "" {
		cAddr := customControl
		wURL := customWeb
		if cAddr == "" && wURL != "" {
			cAddr = resolveNodeInput(wURL).ControlAddr
		}
		if wURL == "" && cAddr != "" {
			wURL = resolveNodeInput(cAddr).WebURL
		}
		return []RegionNode{
			{
				Code:        "CUSTOM",
				Name:        resolveNodeInput(cAddr).Name,
				WebURL:      strings.TrimRight(wURL, "/"),
				ControlAddr: cAddr,
			},
		}
	}

	return fetchLiveNodes(true)
}

func validateWebURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", err
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("URL scheme must be http or https")
	}
	if u.Host == "" {
		return "", errors.New("URL host cannot be empty")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func exeDirectory() string {
	if exe, err := os.Executable(); err == nil {
		if resolved, err2 := filepath.EvalSymlinks(exe); err2 == nil {
			return filepath.Dir(resolved)
		}
		return filepath.Dir(exe)
	}
	return ""
}

func candidatePathsFor(fileName string, preferConfigDir bool) []string {
	var paths []string
	seen := make(map[string]bool)
	add := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			paths = append(paths, clean)
		}
	}

	var cfgPath string
	if configDir, err := os.UserConfigDir(); err == nil && configDir != "" {
		cfgPath = filepath.Join(configDir, "bedrocknode-tunnel", fileName)
	} else if homeDir, err := os.UserHomeDir(); err == nil && homeDir != "" {
		cfgPath = filepath.Join(homeDir, ".config", "bedrocknode-tunnel", fileName)
	}

	if preferConfigDir {
		add(cfgPath)
		if dir := exeDirectory(); dir != "" {
			add(filepath.Join(dir, fileName))
		}
		add(fileName)
	} else {
		if dir := exeDirectory(); dir != "" {
			add(filepath.Join(dir, fileName))
		}
		add(fileName)
		add(cfgPath)
	}
	return paths
}

func candidateTokenPaths() []string {
	return candidatePathsFor(tokenSaveFile, false)
}

func candidateNodePaths() []string {
	return candidatePathsFor(nodeSaveFile, false)
}

func loadSavedToken() (string, string) {
	for _, p := range candidateTokenPaths() {
		if data, err := os.ReadFile(p); err == nil {
			for _, rawLine := range strings.Split(string(data), "\n") {
				saved := strings.TrimSpace(rawLine)
				if saved == "" || strings.HasPrefix(saved, "#") {
					continue
				}
				_, tok := splitOptionalNodeToken(saved)
				if isValidToken(tok) {
					return saved, p
				}
			}
		}
	}
	return "", ""
}

func saveToken(tok string) string {
	for _, p := range candidatePathsFor(tokenSaveFile, true) {
		dir := filepath.Dir(p)
		if dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0700); err != nil {
				continue
			}
		}
		if err := os.WriteFile(p, []byte(tok), 0600); err == nil {
			return p
		}
	}
	return ""
}

func loadSavedNodeAddr() string {
	for _, p := range candidateNodePaths() {
		if data, err := os.ReadFile(p); err == nil {
			raw := strings.TrimSpace(string(data))
			if raw != "" {
				return resolveNodeInput(raw).ControlAddr
			}
		}
	}
	return ""
}

func saveNodeAddr(ctrlAddr string) string {
	ctrlAddr = strings.TrimSpace(ctrlAddr)
	if ctrlAddr == "" {
		return ""
	}
	for _, p := range candidatePathsFor(nodeSaveFile, true) {
		dir := filepath.Dir(p)
		if dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0700); err != nil {
				continue
			}
		}
		if err := os.WriteFile(p, []byte(ctrlAddr), 0600); err == nil {
			return p
		}
	}
	return ""
}

func clearSavedTokens() {
	for _, p := range candidateTokenPaths() {
		_ = os.Remove(p)
	}
	for _, p := range candidateNodePaths() {
		_ = os.Remove(p)
	}
}

func splitOptionalNodeToken(raw string) (string, string) {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "|") {
		parts := strings.Split(s, "|")
		if len(parts) >= 3 {
			// Supports stoner-nodes.txt format: NAME | IP:7000 | TOKEN
			addrPart := strings.TrimSpace(parts[1])
			tokPart := strings.TrimSpace(parts[2])
			if addrPart != "" && isValidToken(tokPart) {
				return resolveNodeInput(addrPart).ControlAddr, tokPart
			}
		}
		nPart := strings.TrimSpace(parts[0])
		tPart := strings.TrimSpace(parts[1])
		if nPart != "" && isValidToken(tPart) {
			return resolveNodeInput(nPart).ControlAddr, tPart
		}
	}
	return "", s
}

func openBrowser(targetURL string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	case "darwin":
		cmd = exec.Command("open", targetURL)
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		path, err := exec.LookPath("xdg-open")
		if err != nil {
			return
		}
		cmd = exec.Command(path, targetURL)
	default:
		return
	}
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func detectOutboundLANIP() string {
	conn, err := net.DialTimeout("udp", "8.8.8.8:80", 3*time.Second)
	if err != nil {
		return "127.0.0.1"
	}
	defer conn.Close()
	if udpAddr, ok := conn.LocalAddr().(*net.UDPAddr); ok && !udpAddr.IP.IsLoopback() {
		return udpAddr.IP.String()
	}
	return "127.0.0.1"
}

func tuneTCPConn(conn net.Conn) {
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetNoDelay(true)
		_ = tcpConn.SetKeepAlive(true)
		_ = tcpConn.SetKeepAlivePeriod(15 * time.Second)
		_ = tcpConn.SetReadBuffer(4 * 1024 * 1024)
		_ = tcpConn.SetWriteBuffer(4 * 1024 * 1024)
	}
}

func tuneUDPConn(conn *net.UDPConn, bufBytes int) {
	if conn != nil {
		_ = conn.SetReadBuffer(bufBytes)
		_ = conn.SetWriteBuffer(bufBytes)
	}
}

func newYamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 20 * time.Second
	cfg.ConnectionWriteTimeout = 35 * time.Second
	cfg.MaxStreamWindowSize = 4 * 1024 * 1024
	cfg.LogOutput = io.Discard
	return cfg
}

func buildLocalUDPCandidates(localUDPIP string, targetPort int) []candConn {
	type targetSpec struct {
		netw string
		addr string
	}
	specs := []targetSpec{
		{"udp4", net.JoinHostPort(localUDPIP, fmt.Sprintf("%d", targetPort))},
		{"udp4", net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", targetPort))},
		{"udp6", net.JoinHostPort("::1", fmt.Sprintf("%d", targetPort))},
	}

	var conns []candConn
	seen := make(map[string]bool)
	for _, s := range specs {
		if seen[s.addr] {
			continue
		}
		seen[s.addr] = true
		rAddr, err := net.ResolveUDPAddr(s.netw, s.addr)
		if err != nil {
			continue
		}
		c, err := net.DialUDP(s.netw, nil, rAddr)
		if err != nil {
			continue
		}
		tuneUDPConn(c, 1*1024*1024)
		conns = append(conns, candConn{label: s.addr, conn: c})
	}
	return conns
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func isValidToken(tok string) bool {
	if len(tok) == 0 || len(tok) > maxTokenLength {
		return false
	}
	for _, r := range tok {
		if r <= 0x20 || r >= 0x7f {
			return false
		}
	}
	return true
}

func readToken(r io.Reader) (string, bool) {
	body, err := io.ReadAll(io.LimitReader(r, maxTokenLength+1))
	if err != nil || len(body) > maxTokenLength {
		return "", false
	}
	tok := strings.TrimSpace(string(body))
	return tok, isValidToken(tok)
}

func obtainOrClaimToken(customControl, customWeb, flagToken string) (string, string) {
	if isValidToken(flagToken) {
		embCtrl, cleanTok := splitOptionalNodeToken(flagToken)
		if embCtrl == "" {
			embCtrl = customControl
		}
		if embCtrl == "" {
			embCtrl = loadSavedNodeAddr()
		}
		return embCtrl, cleanTok
	}

	if saved, path := loadSavedToken(); saved != "" {
		embCtrl, cleanTok := splitOptionalNodeToken(saved)
		if embCtrl == "" {
			embCtrl = customControl
		}
		if embCtrl == "" {
			embCtrl = loadSavedNodeAddr()
		}
		dash.Logf("Loaded saved tunnel token from %s", filepath.Base(path))
		return embCtrl, cleanTok
	}

	nodes := getActiveNodeList(customControl, customWeb)
	claimCode := strings.ToUpper(randomHex(3))

	dash.SetClaimMode(claimCode, nodes)
	dash.Logf("Generated claim code %s — waiting for browser claim...", claimCode)

	if len(nodes) > 0 && nodes[0].WebURL != "" {
		firstLink := fmt.Sprintf("%s/?claim=%s", strings.TrimRight(nodes[0].WebURL, "/"), url.QueryEscape(claimCode))
		openBrowser(firstLink)
	}

	client := &http.Client{Timeout: 4 * time.Second}

	for {
		for _, n := range nodes {
			if n.WebURL == "" {
				continue
			}
			pollUrl := fmt.Sprintf("%s/api/poll-claim?code=%s", strings.TrimRight(n.WebURL, "/"), url.QueryEscape(claimCode))
			resp, err := client.Get(pollUrl)
			if err == nil {
				if resp.StatusCode == http.StatusOK {
					tok, ok := readToken(resp.Body)
					resp.Body.Close()
					if ok {
						embCtrl, cleanTok := splitOptionalNodeToken(tok)
						chosenCtrl := embCtrl
						if chosenCtrl == "" {
							chosenCtrl = n.ControlAddr
						}
						if savedPath := saveToken(cleanTok); savedPath != "" {
							dash.Logf("Tunnel claimed on %s!", n.Name)
						}
						_ = saveNodeAddr(chosenCtrl)
						return chosenCtrl, cleanTok
					}
				} else {
					resp.Body.Close()
				}
			}
		}
		time.Sleep(2500 * time.Millisecond)
	}
}

func sendTunnelToken(conn net.Conn, token string) (*ServerHandshakeResp, error) {
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetWriteDeadline(time.Time{})

	req := ClientHandshakeReq{
		Token:    token,
		Version:  version,
		Client:   "nethernet-client",
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		WantJSON: true,
	}
	payload, err := json.Marshal(req)
	if err != nil || len(payload) == 0 {
		payload = []byte(token)
	}

	if err := writeFramedPacket(conn, payload); err != nil {
		return nil, err
	}
	var ack [1]byte
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	if _, err := io.ReadFull(conn, ack[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errTunnelAlreadyActive
		}
		return nil, err
	}
	switch ack[0] {
	case 0x01:
		emitJSONEvent("connected", map[string]any{"status": "online", "version": version})
		return nil, nil
	case 0x03:
		respBytes, err := readFramedPacket(conn)
		if err != nil {
			return nil, err
		}
		var hs ServerHandshakeResp
		if json.Unmarshal(respBytes, &hs) == nil {
			extraNote := ""
			if len(hs.ExtraTunnels) > 0 {
				extraNote = fmt.Sprintf(" (+%d extra)", len(hs.ExtraTunnels))
			}
			dash.Logf("[%s] Assigned TCP %s:%d | UDP %d-%d%s", hs.RegionCode, hs.PublicIP, hs.TCPPort, hs.UDPStart, hs.UDPEnd, extraNote)
			emitJSONEvent("handshake", map[string]any{
				"status":        "online",
				"version":       version,
				"username":      hs.Username,
				"region_code":   hs.RegionCode,
				"public_ip":     hs.PublicIP,
				"subdomain":     hs.Subdomain,
				"server_type":   hs.ServerType,
				"tcp_port":      hs.TCPPort,
				"udp_start":     hs.UDPStart,
				"udp_end":       hs.UDPEnd,
				"server_props":  hs.ServerProps,
				"geyser_config": hs.GeyserConfig,
				"extra_tunnels": hs.ExtraTunnels,
			})
			return &hs, nil
		}
		return nil, nil
	case 0x02:
		return nil, errTunnelAlreadyActive
	case 0x04:
		return nil, errInvalidToken
	default:
		return nil, fmt.Errorf("unexpected handshake ack 0x%02x", ack[0])
	}
}

func writeFramedPacket(w io.Writer, payload []byte) error {
	n := len(payload)
	if n > 65535 {
		return fmt.Errorf("packet too large: %d", n)
	}
	if n <= 2046 {
		var frame [2048]byte
		binary.BigEndian.PutUint16(frame[:2], uint16(n))
		copy(frame[2:], payload)
		_, err := w.Write(frame[:2+n])
		return err
	}
	frame := make([]byte, 2+n)
	binary.BigEndian.PutUint16(frame[:2], uint16(n))
	copy(frame[2:], payload)
	_, err := w.Write(frame)
	return err
}

func readFramedPacketInto(r io.Reader, buf []byte) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	length := int(binary.BigEndian.Uint16(hdr[:]))
	if length > len(buf) {
		buf = make([]byte, length)
	}
	payload := buf[:length]
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func readFramedPacket(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint16(hdr[:])
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}
func runMultiRegionClients(targets []TokenTarget, localSignaling, localUDPIP string, localUDPDefault int) {
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func(tgt TokenTarget) {
			defer wg.Done()
			runRegionWorker(tgt, localSignaling, localUDPIP, localUDPDefault)
		}(t)
	}
	wg.Wait()
}

func runRegionWorker(tgt TokenTarget, localSignaling, localUDPIP string, localUDPDefault int) {
	var wasAlreadyActive atomic.Bool

	for {
		if !wasAlreadyActive.Load() {
			dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "CONNECTING", false)
		}

		conn, err := net.DialTimeout("tcp", tgt.ControlAddr, 10*time.Second)
		if err != nil {
			wasAlreadyActive.Store(false)
			dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "OFFLINE", false)
			dash.Logf("[%s] Dial failed (%s). Retrying in 5s...", tgt.Code, tgt.ControlAddr)
			time.Sleep(5 * time.Second)
			continue
		}
		tuneTCPConn(conn)

		// Re-detect LAN IP if boot launched before DHCP finished
		if localUDPIP == "" || localUDPIP == "127.0.0.1" {
			if ip := detectOutboundLANIP(); ip != "" && ip != "127.0.0.1" {
				localUDPIP = ip
			}
		}

		hs, err := sendTunnelToken(conn, tgt.Token)
		if err != nil {
			conn.Close()
			if errors.Is(err, errTunnelAlreadyActive) {
				if !wasAlreadyActive.Load() {
					dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "ALREADY_ACTIVE", false)
					dash.Logf("[%s] Tunnel already active elsewhere. Standing by.", tgt.Code)
					wasAlreadyActive.Store(true)
				}
				time.Sleep(30 * time.Second)
				continue
			}
			wasAlreadyActive.Store(false)
			if errors.Is(err, errInvalidToken) {
				dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "AUTH_ERROR", false)
				dash.Logf("[%s] Token rejected on %s (retrying in 30s)", tgt.Code, tgt.Label)
				time.Sleep(30 * time.Second)
			} else {
				dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "OFFLINE", false)
				dash.Logf("[%s] Handshake error: %v (retrying in 5s)", tgt.Code, err)
				time.Sleep(5 * time.Second)
			}
			continue
		}

		if hs != nil {
			dash.UpdateHandshakeTunnels(tgt.Code, *hs)
		}

		sess, err := yamux.Client(conn, newYamuxConfig())
		if err != nil {
			conn.Close()
			dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "OFFLINE", false)
			time.Sleep(3 * time.Second)
			continue
		}

		connectedStart := time.Now()
		stopRawUDP := make(chan struct{})
		var rawUDPStarted atomic.Bool

		go func() {
			select {
			case <-stopRawUDP:
				return
			case <-time.After(1500 * time.Millisecond):
				if !sess.IsClosed() {
					rawUDPStarted.Store(true)
					wasAlreadyActive.Store(false)
					dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "ONLINE", false)
					dash.Logf("[%s] Tunnel ONLINE via %s!", tgt.Code, tgt.Label)
					runRawUDPFastLane(stopRawUDP, tgt.Code, tgt.ControlAddr, tgt.Token, localUDPIP, localUDPDefault)
				}
			}
		}()

		for {
			stream, err := sess.Accept()
			if err != nil {
				if time.Since(connectedStart) < 3*time.Second && !rawUDPStarted.Load() {
					if !wasAlreadyActive.Load() {
						dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "ALREADY_ACTIVE", false)
						dash.Logf("[%s] Tunnel already active elsewhere. Standing by.", tgt.Code)
						wasAlreadyActive.Store(true)
					}
					close(stopRawUDP)
					_ = sess.Close()
					time.Sleep(30 * time.Second)
					goto nextRegionLoop
				}
				wasAlreadyActive.Store(false)
				dash.UpdateRegionState(tgt.Code, tgt.Label, tgt.ControlAddr, "OFFLINE", false)
				dash.Logf("[%s] Disconnected. Reconnecting...", tgt.Code)
				break
			}
			go handleIncomingStream(stream, tgt.Code, localSignaling, localUDPIP, localUDPDefault)
		}

		close(stopRawUDP)
		_ = sess.Close()
		time.Sleep(2 * time.Second)
	nextRegionLoop:
	}
}

func runClient(customControl, customWeb, flagToken, localSignaling, localUDPIP string, localUDPDefault int) {
	targetControl, token := obtainOrClaimToken(customControl, customWeb, flagToken)
	handshakeFailures := 0

	for {
		var authConn net.Conn
		var activeControl string
		var activeHS *ServerHandshakeResp

		if targetControl != "" {
			hubInfo := resolveNodeInput(targetControl)
			if dash.State != "ALREADY_ACTIVE" {
				dash.SetState("CONNECTING", hubInfo.Name, targetControl, false)
				dash.Logf("Dialing %s (%s)...", hubInfo.Name, targetControl)
			}

			conn, err := net.DialTimeout("tcp", targetControl, 10*time.Second)
			if err != nil {
				dash.SetState("OFFLINE", hubInfo.Name, targetControl, false)
				dash.Logf("Connection to %s failed. Retrying in 5s...", targetControl)
				time.Sleep(5 * time.Second)
				continue
			}
			tuneTCPConn(conn)

			hs, err := sendTunnelToken(conn, token)
			if err != nil {
				conn.Close()
				if errors.Is(err, errTunnelAlreadyActive) {
					dash.SetAlreadyActive(hubInfo.Name, targetControl, "You already have your Bedrock Node running on another machine")
					dash.Logf("Tunnel is already active on another machine. Standing by.")
					time.Sleep(30 * time.Second)
					continue
				}
				if errors.Is(err, errInvalidToken) {
					if customControl != "" {
						dash.Logf("Auth rejected on %s — resetting token...", targetControl)
						clearSavedTokens()
						targetControl, token = obtainOrClaimToken(customControl, customWeb, "")
						handshakeFailures = 0
						time.Sleep(3 * time.Second)
						continue
					}
					dash.Logf("Token not on %s — checking other regional hubs...", targetControl)
					targetControl = ""
				} else {
					handshakeFailures++
					dash.SetState("OFFLINE", hubInfo.Name, targetControl, false)
					dash.Logf("Handshake failed (%v). Retrying in 5s...", err)
					if handshakeFailures%handshakeHint == 0 {
						dash.Logf("Tip: Run with -reset-token if you need to claim a new tunnel.")
					}
					time.Sleep(5 * time.Second)
					continue
				}
			} else {
				authConn = conn
				activeControl = targetControl
				activeHS = hs
				handshakeFailures = 0
			}
		}

		if authConn == nil {
			nodes := getActiveNodeList(customControl, customWeb)
			reachable := 0
			rejected := 0
			alreadyRunningNode := ""

			for _, n := range nodes {
				if dash.State != "ALREADY_ACTIVE" {
					dash.SetState("CONNECTING", n.Name, n.ControlAddr, false)
					dash.Logf("Checking regional hub %s...", n.Name)
				}
				conn, err := net.DialTimeout("tcp", n.ControlAddr, 6*time.Second)
				if err != nil {
					continue
				}
				tuneTCPConn(conn)
				reachable++

				hs, err := sendTunnelToken(conn, token)
				if err == nil {
					authConn = conn
					activeControl = n.ControlAddr
					targetControl = n.ControlAddr
					activeHS = hs
					_ = saveNodeAddr(targetControl)
					handshakeFailures = 0
					break
				}
				conn.Close()
				if errors.Is(err, errTunnelAlreadyActive) {
					alreadyRunningNode = n.ControlAddr
					targetControl = n.ControlAddr
					_ = saveNodeAddr(targetControl)
					break
				}
				if errors.Is(err, errInvalidToken) {
					rejected++
				}
			}

			if alreadyRunningNode != "" {
				hubInfo := resolveNodeInput(alreadyRunningNode)
				dash.SetAlreadyActive(hubInfo.Name, alreadyRunningNode, "You already have your Bedrock Node running on another machine")
				dash.Logf("Tunnel is already active on %s. Standing by.", hubInfo.Name)
				time.Sleep(30 * time.Second)
				continue
			}

			if authConn == nil {
				if reachable > 0 && rejected == reachable {
					dash.Logf("Token rejected by all hubs — claiming a fresh tunnel...")
					clearSavedTokens()
					targetControl, token = obtainOrClaimToken(customControl, customWeb, "")
					handshakeFailures = 0
					time.Sleep(3 * time.Second)
					continue
				}
				handshakeFailures++
				dash.SetState("OFFLINE", "Searching Regional Hubs...", "", false)
				dash.Logf("Could not reach regional hubs yet. Retrying in 5s...")
				time.Sleep(5 * time.Second)
				continue
			}
		}

		hubInfo := resolveNodeInput(activeControl)
		if activeHS != nil {
			dash.UpdateHandshakeTunnels(hubInfo.Code, *activeHS)
		}

		sess, err := yamux.Client(authConn, newYamuxConfig())
		if err != nil {
			dash.SetState("OFFLINE", "", activeControl, false)
			dash.Logf("Yamux session error: %v", err)
			authConn.Close()
			time.Sleep(3 * time.Second)
			continue
		}

		connectedStart := time.Now()
		stopRawUDP := make(chan struct{})
		var rawUDPStarted atomic.Bool

		go func() {
			select {
			case <-stopRawUDP:
				return
			case <-time.After(1500 * time.Millisecond):
				if !sess.IsClosed() {
					rawUDPStarted.Store(true)
					dash.SetState("ONLINE", hubInfo.Name, activeControl, false)
					dash.Logf("Tunnel ONLINE via %s!", hubInfo.Name)
					runRawUDPFastLane(stopRawUDP, hubInfo.Code, activeControl, token, localUDPIP, localUDPDefault)
				}
			}
		}()

		for {
			stream, err := sess.Accept()
			if err != nil {
				if time.Since(connectedStart) < 3*time.Second && !rawUDPStarted.Load() {
					dash.SetAlreadyActive(hubInfo.Name, activeControl, "You already have your Bedrock Node running on another machine")
					dash.Logf("Tunnel is already active on another machine. Standing by.")
					close(stopRawUDP)
					_ = sess.Close()
					time.Sleep(30 * time.Second)
					goto nextAttempt
				}
				dash.SetState("OFFLINE", hubInfo.Name, activeControl, false)
				dash.Logf("Tunnel disconnected (%v). Reconnecting...", err)
				break
			}
			go handleIncomingStream(stream, hubInfo.Code, localSignaling, localUDPIP, localUDPDefault)
		}

		close(stopRawUDP)
		_ = sess.Close()
	nextAttempt:
	}
}

func runRawUDPFastLane(stopCh <-chan struct{}, regionCode, controlAddr, token, localUDPIP string, localUDPDefault int) {
	rAddr, err := net.ResolveUDPAddr("udp4", controlAddr)
	if err != nil {
		return
	}
	rawConn, err := net.DialUDP("udp4", nil, rAddr)
	if err != nil {
		return
	}
	tuneUDPConn(rawConn, 8*1024*1024)

	var (
		sessionsMu sync.RWMutex
		sessions   = make(map[rawPlayerKey]*rawLocalSession)
		activeFlag atomic.Bool
	)

	defer func() {
		_ = rawConn.Close()
		sessionsMu.Lock()
		nRemoved := int32(len(sessions))
		for k, s := range sessions {
			s.Close()
			delete(sessions, k)
		}
		if nRemoved > 0 {
			if dash.ActiveUDP.Add(-nRemoved) < 0 {
				dash.ActiveUDP.Store(0)
			}
		}
		sessionsMu.Unlock()
	}()

	go func() {
		<-stopCh
		_ = rawConn.Close()
	}()

	hbPkt := append([]byte{RawUDPMagicHeartbeat}, []byte(token)...)
	_, _ = rawConn.Write(hbPkt)

	go func() {
		ticker := time.NewTicker(8 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				_, _ = rawConn.Write(hbPkt)
			}
		}
	}()

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				now := time.Now().UnixNano()
				sessionsMu.Lock()
				var expired int32
				for k, s := range sessions {
					if now-s.lastActive.Load() > int64(2*time.Minute) {
						s.Close()
						delete(sessions, k)
						expired++
					}
				}
				if expired > 0 {
					if dash.ActiveUDP.Add(-expired) < 0 {
						dash.ActiveUDP.Store(0)
					}
				}
				sessionsMu.Unlock()
			}
		}
	}()

	buf := make([]byte, 65535)
	for {
		n, err := rawConn.Read(buf)
		if err != nil {
			select {
			case <-stopCh:
				return
			default:
				time.Sleep(50 * time.Millisecond)
				continue
			}
		}
		if n < 2 {
			continue
		}

		switch buf[0] {
		case RawUDPMagicHeartbeat:
			if n >= 2 && buf[1] == 0x01 && !activeFlag.Swap(true) {
				dash.SetRegionFastLane(regionCode, true)
				dash.Logf("[%s] RAW UDP FAST-LANE ACTIVE on %s", regionCode, controlAddr)
			}

		case RawUDPMagicData:
			if n <= 9 {
				continue
			}
			pubPort := binary.BigEndian.Uint16(buf[1:3])
			var key rawPlayerKey
			key.pubPort = pubPort
			copy(key.playerIP[:], buf[3:7])
			key.playerPort = binary.BigEndian.Uint16(buf[7:9])
			payload := buf[9:n]
			dash.BytesIn.Add(uint64(len(payload)))

			targetPort := int(pubPort)
			if targetPort == 0 {
				targetPort = localUDPDefault
			}

			nowNano := time.Now().UnixNano()
			sessionsMu.RLock()
			sess, exists := sessions[key]
			sessionsMu.RUnlock()
			if !exists {
				sessionsMu.Lock()
				sess, exists = sessions[key]
				if !exists {
					conns := buildLocalUDPCandidates(localUDPIP, targetPort)
					if len(conns) == 0 {
						sessionsMu.Unlock()
						continue
					}
					sess = &rawLocalSession{conns: conns}
					sess.winnerIdx.Store(-1)
					sess.lastActive.Store(nowNano)
					sessions[key] = sess
					dash.ActiveUDP.Add(1)

					sessStart := time.Now()
					tPort := targetPort
					for idx, cc := range conns {
						go func(i int, c candConn, s *rawLocalSession, k rawPlayerKey, udpPort int, started time.Time) {
							outFrame := make([]byte, 65535+9)
							outFrame[0] = RawUDPMagicData
							binary.BigEndian.PutUint16(outFrame[1:3], k.pubPort)
							copy(outFrame[3:7], k.playerIP[:])
							binary.BigEndian.PutUint16(outFrame[7:9], k.playerPort)

							for {
								rn, rErr := c.conn.Read(outFrame[9:])
								if rErr != nil {
									if w := s.winnerIdx.Load(); w != -1 && w != int32(i) {
										return
									}
									errStr := rErr.Error()
									if strings.Contains(errStr, "forcibly closed") || strings.Contains(errStr, "connection refused") {
										if s.winnerIdx.Load() == -1 && time.Since(started) >= 800*time.Millisecond {
											dash.ReportUDPRefused(regionCode, udpPort)
										}
										time.Sleep(25 * time.Millisecond)
										continue
									}
									return
								}
								s.lastActive.Store(time.Now().UnixNano())
								if s.winnerIdx.CompareAndSwap(-1, int32(i)) {
									dash.ClearUDPRefused(udpPort)
									dash.Logf("[%s] WebRTC UDP connected to Bedrock at %s", regionCode, c.label)
									for j, other := range s.conns {
										if j != i && other.conn != nil {
											_ = other.conn.Close()
										}
									}
								} else if s.winnerIdx.Load() != int32(i) {
									return
								}
								dash.BytesOut.Add(uint64(rn))
								_, _ = rawConn.Write(outFrame[:9+rn])
							}
						}(idx, cc, sess, key, tPort, sessStart)
					}
				}
				sessionsMu.Unlock()
			}
			sess.lastActive.Store(nowNano)

			wIdx := int(sess.winnerIdx.Load())
			if wIdx >= 0 && wIdx < len(sess.conns) {
				_, _ = sess.conns[wIdx].conn.Write(payload)
			} else {
				for _, c := range sess.conns {
					_, _ = c.conn.Write(payload)
				}
			}
		}
	}
}

var tcpCopyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 65536)
		return &b
	},
}

func handleIncomingStream(stream net.Conn, regionCode, localSignaling, localUDPIP string, localUDPDefault int) {
	defer stream.Close()

	typeBuf := make([]byte, 1)
	if _, err := io.ReadFull(stream, typeBuf); err != nil {
		return
	}

	switch typeBuf[0] {
	case StreamTypeHTTP, StreamTypeTCP, StreamTypeTCPMapped:
		targetSignaling := localSignaling
		if typeBuf[0] == StreamTypeTCPMapped {
			var portBuf [2]byte
			if _, err := io.ReadFull(stream, portBuf[:]); err != nil {
				return
			}
			mappedPort := int(binary.BigEndian.Uint16(portBuf[:]))
			if mappedPort > 0 {
				host, _, err := net.SplitHostPort(localSignaling)
				if err != nil || host == "" {
					host = "127.0.0.1"
				}
				targetSignaling = net.JoinHostPort(host, fmt.Sprintf("%d", mappedPort))
			}
		}

		localConn, err := net.DialTimeout("tcp", targetSignaling, 5*time.Second)
		if err != nil {
			dash.Logf("[%s] Local Bedrock server unreachable at %s", regionCode, targetSignaling)
			return
		}
		defer localConn.Close()
		tuneTCPConn(localConn)

		oldIPs, newIP := dash.GetRewriteIPs(regionCode)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			bufPtr := tcpCopyBufPool.Get().(*[]byte)
			defer tcpCopyBufPool.Put(bufPtr)
			n, _ := io.CopyBuffer(localConn, stream, *bufPtr)
			if n > 0 {
				dash.BytesIn.Add(uint64(n))
			}
			if tc, ok := localConn.(*net.TCPConn); ok {
				_ = tc.CloseWrite()
			}
		}()
		go func() {
			defer wg.Done()
			copyAndRewriteSignaling(stream, localConn, oldIPs, newIP)
			_ = stream.Close()
		}()
		wg.Wait()

	case StreamTypeUDP:
		var portBuf [2]byte
		if _, err := io.ReadFull(stream, portBuf[:]); err != nil {
			return
		}
		targetPort := int(binary.BigEndian.Uint16(portBuf[:]))
		if targetPort == 0 {
			targetPort = localUDPDefault
		}

		conns := buildLocalUDPCandidates(localUDPIP, targetPort)
		if len(conns) == 0 {
			return
		}
		defer func() {
			for _, c := range conns {
				_ = c.conn.Close()
			}
		}()

		var (
			writeMu   sync.Mutex
			winnerIdx atomic.Int32
		)
		winnerIdx.Store(-1)
		yamuxStart := time.Now()

		for idx, cc := range conns {
			go func(i int, c candConn) {
				buf := make([]byte, 65535)
				for {
					n, err := c.conn.Read(buf)
					if err != nil {
						if w := winnerIdx.Load(); w != -1 && w != int32(i) {
							return
						}
						errStr := err.Error()
						if strings.Contains(errStr, "forcibly closed") || strings.Contains(errStr, "connection refused") {
							if winnerIdx.Load() == -1 && time.Since(yamuxStart) >= 800*time.Millisecond {
								dash.ReportUDPRefused(regionCode, targetPort)
							}
							time.Sleep(50 * time.Millisecond)
							continue
						}
						return
					}
					if winnerIdx.CompareAndSwap(-1, int32(i)) {
						dash.ClearUDPRefused(targetPort)
						dash.Logf("Yamux UDP fallback active to %s", c.label)
						for j, other := range conns {
							if j != i && other.conn != nil {
								_ = other.conn.Close()
							}
						}
					} else if winnerIdx.Load() != int32(i) {
						return
					}
					dash.BytesOut.Add(uint64(n))
					writeMu.Lock()
					wErr := writeFramedPacket(stream, buf[:n])
					writeMu.Unlock()
					if wErr != nil {
						_ = stream.Close()
						return
					}
				}
			}(idx, cc)
		}

		inBuf := make([]byte, 65535)
		for {
			pkt, err := readFramedPacketInto(stream, inBuf)
			if err != nil {
				break
			}
			dash.BytesIn.Add(uint64(len(pkt)))
			wIdx := int(winnerIdx.Load())
			if wIdx >= 0 && wIdx < len(conns) {
				_, _ = conns[wIdx].conn.Write(pkt)
				continue
			}
			for _, c := range sessConns(conns) {
				_, _ = c.conn.Write(pkt)
			}
		}
	}
}
func sessConns(conns []candConn) []candConn {
	return conns
}

func replaceAllIPs(src []byte, oldBytes [][]byte, newBytes []byte) []byte {
	out := src
	for _, ob := range oldBytes {
		if bytes.Contains(out, ob) {
			out = bytes.ReplaceAll(out, ob, newBytes)
		}
	}
	return out
}

func copyAndRewriteSignaling(dst io.Writer, src io.Reader, oldIPs []string, newIP string) {
	if len(oldIPs) == 0 || newIP == "" {
		bufPtr := tcpCopyBufPool.Get().(*[]byte)
		defer tcpCopyBufPool.Put(bufPtr)
		n, _ := io.CopyBuffer(dst, src, *bufPtr)
		if n > 0 {
			dash.BytesOut.Add(uint64(n))
		}
		return
	}

	br := bufio.NewReaderSize(src, 65536)
	var oldBytes [][]byte
	for _, ip := range oldIPs {
		if ip != "" && ip != newIP {
			oldBytes = append(oldBytes, []byte(ip))
		}
	}
	if len(oldBytes) == 0 {
		bufPtr := tcpCopyBufPool.Get().(*[]byte)
		defer tcpCopyBufPool.Put(bufPtr)
		n, _ := io.CopyBuffer(dst, br, *bufPtr)
		if n > 0 {
			dash.BytesOut.Add(uint64(n))
		}
		return
	}
	newBytes := []byte(newIP)
	loopBufPtr := tcpCopyBufPool.Get().(*[]byte)
	defer tcpCopyBufPool.Put(loopBufPtr)
	loopBuf := *loopBufPtr

	for {
		peek, err := br.Peek(5)
		if err != nil {
			if len(peek) > 0 {
				rest, _ := io.ReadAll(br)
				replaced := replaceAllIPs(rest, oldBytes, newBytes)
				nw, _ := dst.Write(replaced)
				if nw > 0 {
					dash.BytesOut.Add(uint64(nw))
				}
			}
			return
		}

		if !bytes.Equal(peek, []byte("HTTP/")) {
			n, rErr := br.Read(loopBuf[:32768])
			if n > 0 {
				replaced := replaceAllIPs(loopBuf[:n], oldBytes, newBytes)
				nw, _ := dst.Write(replaced)
				if nw > 0 {
					dash.BytesOut.Add(uint64(nw))
				}
			}
			if rErr != nil {
				return
			}
			continue
		}

		var headerLines []string
		contentLen := -1
		for {
			line, lErr := br.ReadString('\n')
			if lErr != nil {
				if line != "" {
					nw, _ := dst.Write([]byte(line))
					if nw > 0 {
						dash.BytesOut.Add(uint64(nw))
					}
				}
				return
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
				valStr := strings.TrimSpace(trimmed[len("content-length:"):])
				if v, convErr := strconv.Atoi(valStr); convErr == nil {
					contentLen = v
				}
			}
			headerLines = append(headerLines, trimmed)
		}

		var body []byte
		if contentLen > 0 {
			body = make([]byte, contentLen)
			_, rErr := io.ReadFull(br, body)
			if rErr != nil {
				return
			}
			body = replaceAllIPs(body, oldBytes, newBytes)
		}

		var outBuf bytes.Buffer
		for _, h := range headerLines {
			if contentLen >= 0 && strings.HasPrefix(strings.ToLower(h), "content-length:") {
				outBuf.WriteString(fmt.Sprintf("Content-Length: %d\r\n", len(body)))
			} else {
				outBuf.WriteString(h + "\r\n")
			}
		}
		outBuf.WriteString("\r\n")
		outBuf.Write(body)

		nw, wErr := dst.Write(outBuf.Bytes())
		if nw > 0 {
			dash.BytesOut.Add(uint64(nw))
		}
		if wErr != nil {
			return
		}
	}
}

// ============================================================================
// Phase A Diagnostics: Rolling Log, -check-bds, and -doctor (Auto-Redacted)
// ============================================================================

var (
	rollingLogMu   sync.Mutex
	rollingLogPath string
)

func resolveRollingLogPath() string {
	if rollingLogPath != "" {
		return rollingLogPath
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "tunnel.log")
		if f, err := os.OpenFile(cand, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600); err == nil {
			f.Close()
			rollingLogPath = cand
			return cand
		}
	}
	if cfgDir, err := os.UserConfigDir(); err == nil {
		dir := filepath.Join(cfgDir, "bedrocknode-tunnel")
		_ = os.MkdirAll(dir, 0700)
		rollingLogPath = filepath.Join(dir, "tunnel.log")
		return rollingLogPath
	}
	rollingLogPath = "tunnel.log"
	return rollingLogPath
}

func appendRollingLog(msg string) {
	rollingLogMu.Lock()
	defer rollingLogMu.Unlock()

	p := resolveRollingLogPath()
	const maxLogBytes = 2 * 1024 * 1024 // 2 MB cap
	if info, err := os.Stat(p); err == nil && info.Size() >= maxLogBytes {
		_ = os.Remove(p + ".1")
		_ = os.Rename(p, p+".1")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	ts := time.Now().Format("2006-01-02 15:04:05")
	clean := strings.TrimRight(msg, "\r\n")
	_, _ = fmt.Fprintf(f, "[%s] %s\n", ts, clean)
}

func redactSensitiveText(in string) (string, int) {
	count := 0
	out := in

	// Redact REGION|IP:PORT|TOKEN or REGION|TOKEN patterns
	reTok := regexp.MustCompile(`(?i)\b([A-Z]{2,6}\|(?:[^|\s]+\|)?)[A-Za-z0-9_\-]{16,}\b`)
	out = reTok.ReplaceAllStringFunc(out, func(m string) string {
		count++
		parts := strings.Split(m, "|")
		parts[len(parts)-1] = "[REDACTED_TOKEN]"
		return strings.Join(parts, "|")
	})

	// Redact standalone token= / Bearer values
	reKey := regexp.MustCompile(`(?i)(token[=:\s]+|bearer\s+)[A-Za-z0-9_\-\.]{12,}`)
	out = reKey.ReplaceAllStringFunc(out, func(m string) string {
		count++
		idx := strings.IndexAny(m, "=: ")
		if idx > 0 {
			return m[:idx+1] + "[REDACTED]"
		}
		return "[REDACTED]"
	})

	// Redact local OS username from file paths
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		base := filepath.Base(home)
		if len(base) >= 3 && strings.Contains(out, home) {
			count++
			out = strings.ReplaceAll(out, home, strings.Replace(home, base, "[USER]", 1))
		}
	}
	return out, count
}

func findServerProperties(explicit string) string {
	if explicit != "" && strings.ToLower(explicit) != "auto" {
		return explicit
	}
	candidates := []string{"server.properties", filepath.Join("..", "server.properties")}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "server.properties"),
			filepath.Join(dir, "..", "server.properties"),
		)
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func isJavaServerProperties(props map[string]string) bool {
	if _, ok := props["transport"]; ok {
		return false
	}
	if _, ok := props["server-udp-ports"]; ok {
		return false
	}
	if _, ok := props["enable-rcon"]; ok {
		return true
	}
	if _, ok := props["query.port"]; ok {
		return true
	}
	if _, ok := props["enforce-secure-profile"]; ok {
		return true
	}
	return props["server-port"] == "25565"
}

func stripYAMLInlineComment(s string) string {
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return strings.TrimSpace(s)
}

func inspectGeyserConfig(path, localTCP string) []string {
	var findings []string
	f, err := os.Open(path)
	if err != nil {
		return []string{fmt.Sprintf("[ERROR] Could not open %s: %v", path, err)}
	}
	defer f.Close()

	vals := map[string]string{}
	section := ""
	subSection := ""
	subIndent := 0

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		raw := strings.TrimPrefix(sc.Text(), "\uFEFF")
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "-") {
			continue
		}
		indent := 0
		for _, ch := range raw {
			if ch == ' ' {
				indent++
			} else if ch == '\t' {
				indent += 2
			} else {
				break
			}
		}
		k, v, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = stripYAMLInlineComment(v)
		v = strings.Trim(v, `"'`)

		if indent == 0 {
			section = k
			subSection = ""
			subIndent = 0
			if v != "" {
				vals[k] = v
			}
			continue
		}
		if v == "" {
			subSection = k
			subIndent = indent
			continue
		}
		if subSection != "" && indent > subIndent {
			vals[section+"."+subSection+"."+k] = v
		} else {
			subSection = ""
			subIndent = 0
			if section != "" {
				vals[section+"."+k] = v
			} else {
				vals[k] = v
			}
		}
	}

	findings = append(findings, "[INFO] Detected GeyserMC crossplay config (YAML)")

	transport := strings.ToLower(vals["bedrock.transport"])
	switch transport {
	case "nethernet":
		findings = append(findings, "[OK]   bedrock.transport=nethernet")
	case "both":
		findings = append(findings, "[OK]   bedrock.transport=both (NetherNet + RakNet)")
	case "":
		findings = append(findings, "[WARN] bedrock.transport is missing (Geyser defaults to RakNet; set transport: nethernet for Bedrock 26.60+)")
	default:
		findings = append(findings, fmt.Sprintf("[WARN] bedrock.transport=%s (expected nethernet or both for BedrockNode)", transport))
	}

	addr := strings.ToLower(vals["bedrock.address"])
	if addr == "127.0.0.1" || addr == "localhost" || addr == "::1" {
		findings = append(findings, fmt.Sprintf("[WARN] bedrock.address=%s (Geyser NetherNet does not work on loopback; set address: 0.0.0.0)", vals["bedrock.address"]))
	} else if addr != "" {
		findings = append(findings, fmt.Sprintf("[OK]   bedrock.address=%s", vals["bedrock.address"]))
	}

	if strings.EqualFold(vals["bedrock.clone-remote-port"], "true") {
		findings = append(findings, "[WARN] bedrock.clone-remote-port=true conflicts with built-in TCP signaling (set false and use a dedicated Bedrock port, not 25565)")
	}

	sigMode := strings.ToLower(vals["bedrock.signaling.mode"])
	if sigMode == "" {
		sigMode = strings.ToLower(vals["signaling.mode"])
	}
	if strings.EqualFold(vals["bedrock.signaling.stun-discovery"], "true") {
		findings = append(findings, "[WARN] bedrock.signaling.stun-discovery=true (BedrockNode recommends stun-discovery: false with advertise-addresses)")
	}
	if sigMode == "nxs" {
		findings = append(findings, "[WARN] signaling.mode=nxs uses external signaling instead of local TCP (set signaling.mode: builtin for BedrockNode TCP forwarding)")
	} else if sigMode != "" {
		findings = append(findings, fmt.Sprintf("[OK]   signaling.mode=%s", sigMode))
	}

	_, expectedPort, _ := net.SplitHostPort(localTCP)
	bedrockPort := vals["bedrock.port"]
	sigPort := vals["bedrock.signaling.builtin.port"]
	if sigPort == "" {
		sigPort = vals["signaling.builtin.port"]
	}
	if sigPort == "" {
		sigPort = vals["signaling.port"]
	}
	effectiveTCP := bedrockPort
	if sigPort != "" {
		effectiveTCP = sigPort
	}
	if effectiveTCP != "" && expectedPort != "" && effectiveTCP != expectedPort {
		findings = append(findings, fmt.Sprintf("[WARN] Geyser TCP signaling port (%s) does not match tunnel -local-http port (%s)", effectiveTCP, expectedPort))
	} else if effectiveTCP != "" {
		findings = append(findings, fmt.Sprintf("[OK]   Geyser TCP signaling port=%s matches tunnel target", effectiveTCP))
	}

	webrtcPort := vals["bedrock.webrtc-port"]
	if webrtcPort == "0" {
		findings = append(findings, "[WARN] bedrock.webrtc-port=0 picks a random port on restart (set your fixed hub UDP port instead)")
	} else if transport == "both" && (webrtcPort == "" || webrtcPort == bedrockPort) {
		findings = append(findings, "[WARN] bedrock.transport=both requires bedrock.webrtc-port to be set to a different UDP port than bedrock.port")
	} else if webrtcPort != "" {
		findings = append(findings, fmt.Sprintf("[OK]   bedrock.webrtc-port=%s (ensure this matches your hub's assigned UDP port or -local-udp-port)", webrtcPort))
	} else if bedrockPort != "" {
		findings = append(findings, fmt.Sprintf("[INFO] bedrock.webrtc-port unset (Geyser uses single UDP port %s; match this to your hub UDP port or set webrtc-port)", bedrockPort))
	}
	return findings
}

func inspectServerProperties(path, localTCP string) []string {
	lower := strings.ToLower(path)
	if strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml") {
		return inspectGeyserConfig(path, localTCP)
	}

	var findings []string
	f, err := os.Open(path)
	if err != nil {
		return []string{fmt.Sprintf("[ERROR] Could not open %s: %v", path, err)}
	}
	defer f.Close()

	props := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\uFEFF"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			props[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}

	if isJavaServerProperties(props) {
		if geyser := findGeyserConfigInDir(filepath.Dir(path)); geyser != "" {
			return inspectGeyserConfig(geyser, localTCP)
		}
		return []string{
			"[INFO] This looks like a Java Edition server.properties (not Bedrock Dedicated Server).",
			"[WARN] For Java + GeyserMC crossplay, pass your Geyser config.yml path: -check-bds \"C:\\path\\to\\plugins\\Geyser-Spigot\\config.yml\"",
		}
	}

	transport := strings.ToLower(props["transport"])
	if transport == "" {
		findings = append(findings, "[WARN] 'transport' is missing (BDS 26.60+ requires transport=nethernet to avoid Error 149)")
	} else if transport != "nethernet" {
		findings = append(findings, fmt.Sprintf("[WARN] transport=%s (expected transport=nethernet for BedrockNode)", transport))
	} else {
		findings = append(findings, "[OK]   transport=nethernet")
	}

	_, expectedPort, _ := net.SplitHostPort(localTCP)
	srvPort := props["server-port"]
	if srvPort != "" && expectedPort != "" && srvPort != expectedPort {
		findings = append(findings, fmt.Sprintf("[WARN] server-port=%s does not match tunnel -local-http port (%s)", srvPort, expectedPort))
	} else if srvPort != "" {
		findings = append(findings, fmt.Sprintf("[OK]   server-port=%s matches tunnel target", srvPort))
	}

	if ip := props["server-ip"]; ip != "" && ip != "0.0.0.0" && ip != "127.0.0.1" {
		findings = append(findings, fmt.Sprintf("[WARN] server-ip=%s (leaving server-ip blank or 0.0.0.0 avoids local loopback issues)", ip))
	}

	udpPorts := props["server-udp-ports"]
	if udpPorts == "" {
		findings = append(findings, "[INFO] server-udp-ports not set (BDS will use defaults; verify they match your dashboard UDP range)")
	} else {
		findings = append(findings, fmt.Sprintf("[OK]   server-udp-ports=%s", udpPorts))
	}
	return findings
}
func runBDSCheckCLI(pathFlag, localTCP string) int {
	p := findServerPropertiesForTarget(pathFlag, localTCP)
	if p == "" {
		fmt.Println("No server.properties found automatically. Pass a path with: nethernet-client -check-bds C:\\path\\to\\server.properties")
		return 1
	}
	fmt.Printf("Checking Bedrock config: %s\n", p)
	for _, line := range inspectServerProperties(p, localTCP) {
		fmt.Println(" ", line)
	}
	return 0
}

func tailLines(path string, maxLines int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > maxLines {
			lines = lines[len(lines)-maxLines:]
		}
	}
	return lines
}

func runDoctorCLI(webURL, localTCP, bdsPath, outOverride string) int {
	var b strings.Builder
	fmt.Fprintf(&b, "=== BedrockNode Tunnel Doctor Report ===\n")
	fmt.Fprintf(&b, "Generated : %s\n", time.Now().Format(time.RFC3339))
	fmt.Fprintf(&b, "Version   : %s\n", version)
	fmt.Fprintf(&b, "OS / Arch : %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&b, "Local TCP : %s\n", localTCP)
	fmt.Fprintf(&b, "Web URL   : %s\n\n", webURL)

	// 1. Local TCP check
	start := time.Now()
	conn, err := net.DialTimeout("tcp", localTCP, 2*time.Second)
	if err != nil {
		fmt.Fprintf(&b, "[LOCAL TCP] FAIL - %s unreachable (%v)\n", localTCP, err)
	} else {
		conn.Close()
		fmt.Fprintf(&b, "[LOCAL TCP] OK   - %s responded in %v\n", localTCP, time.Since(start).Round(time.Millisecond))
	}

	// 2. Hub HTTPS /api/version latency check
	client := &http.Client{Timeout: 4 * time.Second}
	apiStart := time.Now()
	resp, err := client.Get(strings.TrimRight(webURL, "/") + "/api/version")
	if err != nil {
		fmt.Fprintf(&b, "[HUB API]   FAIL - %v\n", err)
	} else {
		body := make([]byte, 64)
		n, _ := resp.Body.Read(body)
		resp.Body.Close()
		fmt.Fprintf(&b, "[HUB API]   OK   - HTTP %d (%s) in %v\n",
			resp.StatusCode, strings.TrimSpace(string(body[:n])), time.Since(apiStart).Round(time.Millisecond))
	}

	// 3. Optional server.properties check
	if p := findServerPropertiesForTarget(bdsPath, localTCP); p != "" {
		fmt.Fprintf(&b, "\n=== server.properties (%s) ===\n", p)
		for _, line := range inspectServerProperties(p, localTCP) {
			fmt.Fprintf(&b, "%s\n", line)
		}
	} else {
		fmt.Fprintf(&b, "\n=== server.properties ===\n(Not found in current/parent folder; pass -check-bds <path> to include)\n")
	}

	// 4. Recent rolling log lines
	logPath := resolveRollingLogPath()
	fmt.Fprintf(&b, "\n=== Recent Log (%s) ===\n", logPath)
	recent := tailLines(logPath, 80)
	if len(recent) == 0 {
		fmt.Fprintf(&b, "(No tunnel.log entries yet)\n")
	} else {
		for _, l := range recent {
			fmt.Fprintf(&b, "%s\n", l)
		}
	}

	redacted, nRedacted := redactSensitiveText(b.String())
	outPath := strings.TrimSpace(outOverride)
	if outPath == "" {
		portTag := "default"
		if _, port, err := net.SplitHostPort(strings.TrimSpace(localTCP)); err == nil && port != "" {
			portTag = port
		}
		outPath = fmt.Sprintf("bedrocknode-doctor-%s.txt", portTag)
	}
	if err := os.WriteFile(outPath, []byte(redacted), 0600); err != nil {
		fmt.Printf("Failed to write %s: %v\n", outPath, err)
		return 1
	}
	fmt.Printf("Doctor report saved to %s (%d sensitive item(s) redacted).\n", outPath, nRedacted)
	return 0
}

func bdsMapCachePath() string {
	return filepath.Join(filepath.Dir(resolveRollingLogPath()), "bds_paths.json")
}

func loadBDSPathMap() map[string]string {
	m := map[string]string{}
	data, err := os.ReadFile(bdsMapCachePath())
	if err != nil {
		return m
	}
	_ = json.Unmarshal(data, &m)
	return m
}

func saveBDSPathForTarget(localTCP, propPath string) {
	abs, err := filepath.Abs(propPath)
	if err != nil {
		return
	}
	m := loadBDSPathMap()
	key := strings.TrimSpace(localTCP)
	if key == "" {
		key = "default"
	}
	m[key] = abs
	if raw, err := json.MarshalIndent(m, "", "  "); err == nil {
		_ = os.WriteFile(bdsMapCachePath(), append(raw, '\n'), 0600)
	}
}

func loadCachedBDSPathForTarget(localTCP string) string {
	m := loadBDSPathMap()
	keys := []string{strings.TrimSpace(localTCP)}
	if _, port, err := net.SplitHostPort(strings.TrimSpace(localTCP)); err == nil && port != "" {
		keys = append(keys, "127.0.0.1:"+port, ":"+port)
	}
	keys = append(keys, "default")
	for _, k := range keys {
		if k == "" {
			continue
		}
		if p, ok := m[k]; ok && p != "" {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	return ""
}

func findGeyserConfigInDir(dir string) string {
	patterns := []string{
		filepath.Join(dir, "plugins", "Geyser-*", "config.yml"),
		filepath.Join(dir, "config", "Geyser-*", "config.yml"),
		filepath.Join(dir, "Geyser-*", "config.yml"),
		filepath.Join(dir, "config.yml"),
	}
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, m := range matches {
			if info, err := os.Stat(m); err == nil && !info.IsDir() {
				if raw, err := os.ReadFile(m); err == nil {
					txt := string(raw)
					if strings.Contains(txt, "bedrock:") && (strings.Contains(txt, "remote:") || strings.Contains(txt, "transport:") || strings.Contains(txt, "signaling:")) {
						return m
					}
				}
			}
		}
	}
	return ""
}

func findServerPropertiesForTarget(explicit, localTCP string) string {
	clean := strings.TrimSpace(explicit)
	if clean != "" && !strings.EqualFold(clean, "auto") {
		if info, err := os.Stat(clean); err == nil {
			if !info.IsDir() {
				saveBDSPathForTarget(localTCP, clean)
				return clean
			}
			if geyser := findGeyserConfigInDir(clean); geyser != "" {
				saveBDSPathForTarget(localTCP, geyser)
				return geyser
			}
			cand := filepath.Join(clean, "server.properties")
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				saveBDSPathForTarget(localTCP, cand)
				return cand
			}
		}
		return clean
	}

	if cached := loadCachedBDSPathForTarget(localTCP); cached != "" {
		return cached
	}

	dirs := []string{".", ".."}
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		dirs = append(dirs, d, filepath.Join(d, ".."))
	}
	for _, d := range dirs {
		if geyser := findGeyserConfigInDir(d); geyser != "" {
			saveBDSPathForTarget(localTCP, geyser)
			return geyser
		}
		c := filepath.Join(d, "server.properties")
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			saveBDSPathForTarget(localTCP, c)
			return c
		}
	}
	return ""
}
