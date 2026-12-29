# Bedrock Node Tunnel Client (`v1.4.4`) — Complete Command Reference

Copy-paste command guide for **Windows (PowerShell)** and **Linux (Bash)** covering every CLI flag, diagnostics (`-doctor` / `-check-bds`), background services, multi-region, multi-server, and troubleshooting.

* **Web Dashboard:** https://bedrocknode.net
* **Headless Linux / OMV / AMP / Crafty / Docker Guide:** https://bedrocknode.net/guides/linux-omv-amp-crafty-docker

> **Command Name Note:**
> * If you installed using `install.ps1` (Windows) or `install.sh` / `.deb` (Linux), run **`nethernet-client`**.
> * If you downloaded the standalone binary into a folder without installing it, run **`.\nethernet-client.exe`** (Windows PowerShell) or **`./nethernet-client`** (Linux) from that folder.

---

## 1. Install, Update & Uninstall

Running the installer again safely updates `nethernet-client` while keeping your saved token and region settings.

**Windows (PowerShell):**
```powershell
# Install or update to the latest release
irm https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.ps1 | iex
```

**Linux (Bash — Ubuntu, Debian, Arch, Raspberry Pi, etc.):**
```bash
# Install or update to the latest release
curl -fsSL https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.sh | bash

# Uninstall client & service (keeps your saved token)
curl -fsSL https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.sh | bash -s -- uninstall

# Uninstall client, service, AND saved token/data
curl -fsSL https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.sh | bash -s -- uninstall --purge-data
```

**Linux Manual Packages:**
```bash
# Debian / Ubuntu (amd64)
sudo apt install ./bedrocknode-tunnel_1.4.4_amd64.deb

# Debian / Ubuntu / Raspberry Pi (arm64)
sudo apt install ./bedrocknode-tunnel_1.4.4_arm64.deb

# Arch Linux / Manjaro (put PKGBUILD + bedrocknode-tunnel-1.4.4.tar.gz in same folder)
makepkg -si

# Standalone Linux binary (swap amd64 for arm64 on ARM/Pi)
sudo curl -fsSL https://github.com/stonercraft420/BedrockNodeTunnel/releases/latest/download/nethernet-client-linux-amd64 -o /usr/local/bin/nethernet-client && sudo chmod +x /usr/local/bin/nethernet-client
```

---

## 2. Everyday Commands (Start, Re-Attach, Stop, Version, Help)

**Windows (PowerShell):**
```powershell
# Start tunnel (first run shows a 6-digit claim code; if already running, re-attaches live view)
.\nethernet-client.exe

# Check installed version
.\nethernet-client.exe -version

# Show all built-in CLI flags
.\nethernet-client.exe --help

# Check if the tunnel is currently running in the background
Get-Process nethernet-client* -ErrorAction SilentlyContinue

# Force-stop any running tunnel process
Stop-Process -Name "nethernet-client*" -Force
```

**Linux (Bash):**
```bash
# Start tunnel (first run shows a 6-digit claim code; if already running, re-attaches live view)
nethernet-client

# Check installed version
nethernet-client -version

# Show all built-in CLI flags
nethernet-client --help

# Check if the tunnel is currently running
pgrep -a nethernet-client

# Stop background service / kill stray process
systemctl --user stop bedrocknode-tunnel 2>/dev/null; killall nethernet-client 2>/dev/null
```

> **Live Re-Attach (`127.0.0.1:47339`):** Running `nethernet-client` while a tunnel is already active opens a live dashboard (like `screen -r`). Press **`Ctrl + C`** to detach — **the background tunnel stays online**.

---

## 3. Diagnostics & Config Checks (`-doctor` & `-check-bds`)

Exports a redacted support report (tokens and sensitive values are automatically scrubbed) and checks Bedrock `server.properties` or Geyser `config.yml` for NetherNet/UDP issues.

**Windows (PowerShell):**
```powershell
# Full doctor diagnostics + auto-locate and check Bedrock/Geyser config (recommended for support)
.\nethernet-client.exe -doctor -check-bds auto

# Full doctor diagnostics only (saves bedrocknode-doctor-<port>.txt)
.\nethernet-client.exe -doctor

# Doctor targeting a 2nd server, specific config file, and custom output file
.\nethernet-client.exe -doctor -check-bds "C:\Servers\BDS2\server.properties" -local-http 127.0.0.1:19134 -doctor-out bds2-doctor.txt

# Check Bedrock server.properties or Geyser config.yml only (auto-find)
.\nethernet-client.exe -check-bds auto

# Check a specific Bedrock or Geyser config file
.\nethernet-client.exe -check-bds "C:\Servers\Paper\plugins\Geyser-Spigot\config.yml"
```

**Linux (Bash):**
```bash
# Full doctor diagnostics + auto-locate and check Bedrock/Geyser config (recommended for support)
nethernet-client -doctor -check-bds auto

# Full doctor diagnostics only (saves bedrocknode-doctor-<port>.txt)
nethernet-client -doctor

# Doctor targeting a 2nd server, specific config file, and custom output file
nethernet-client -doctor -check-bds "/home/$USER/bds2/server.properties" -local-http 127.0.0.1:19134 -doctor-out bds2-doctor.txt

# Check Bedrock server.properties or Geyser config.yml only (auto-find)
nethernet-client -check-bds auto

# Check a specific Bedrock or Geyser config file
nethernet-client -check-bds "/home/$USER/server/plugins/Geyser-Spigot/config.yml"
```

---

## 4. Regional Hubs & Multi-Region Linking (`-node` / `-nodes`)

| Code | Hub | Domain | Accepted Aliases |
| :--- | :--- | :--- | :--- |
| `US` | US Northeast / Canada (Montreal) | `bedrocknode.net` | `USEAST`, `US-EAST`, `MONTREAL`, `MTRL` |
| `CHI` | US Midwest (Chicago) | `chicago.bedrocknode.net` | `CHICAGO`, `MIDWEST`, `US-MIDWEST`, `IL` |
| `TX` | US South / Central (Dallas) | `texas.bedrocknode.net` | `DALLAS`, `TEXAS`, `US-CENTRAL`, `US-SOUTH` |
| `CALI` | US West (California) | `cali.bedrocknode.net` | `CALIFORNIA`, `WEST`, `US-WEST`, `USW`, `PALOALTO` |
| `UK` | Europe (London) | `uk.bedrocknode.net` | `LONDON`, `EU`, `EUROPE`, `GB` |
| `BR` | South America (Brazil) | `southa.bedrocknode.net` | `BRAZIL`, `SA`, `SOUTHA` |
| `ASIA` | Asia-Pacific (Singapore) | `asia.bedrocknode.net` | `SG`, `SINGAPORE`, `AP` |
| `OC` | Oceania (Sydney) | `oceania.bedrocknode.net` | `OCEANIA`, `SYDNEY`, `AU`, `AUS`, `NZ` |

**Windows (PowerShell):**
```powershell
# Connect to a specific hub (e.g. Chicago)
.\nethernet-client.exe -node CHI

# Connect to a custom VPS domain or IP
.\nethernet-client.exe -node chicago.bedrocknode.net

# Multi-region linking (Global Pro) — specific hubs or all hubs
.\nethernet-client.exe -nodes US,CHI,TX
.\nethernet-client.exe -nodes all

# Explicit VPS control address or custom dashboard URL
.\nethernet-client.exe -control 45.63.71.52:7000
.\nethernet-client.exe -web https://bedrocknode.net
```

**Linux (Bash):**
```bash
# Connect to a specific hub (e.g. Chicago)
nethernet-client -node CHI

# Connect to a custom VPS domain or IP
nethernet-client -node chicago.bedrocknode.net

# Multi-region linking (Global Pro) — specific hubs or all hubs
nethernet-client -nodes US,CHI,TX
nethernet-client -nodes all

# Explicit VPS control address or custom dashboard URL
nethernet-client -control 45.63.71.52:7000
nethernet-client -web https://bedrocknode.net
```

---

## 5. Multi-Server & Custom Local Network Flags

Use these when running more than one Bedrock/Geyser server on the same PC, or when overriding automatic LAN IP / UDP port detection.

**Windows (PowerShell):**
```powershell
# Forward a 2nd Bedrock or Geyser server listening on local port 19134
.\nethernet-client.exe -local-http 127.0.0.1:19134

# Force a specific local LAN IP for UDP forwarding
.\nethernet-client.exe -local-udp-ip 192.168.1.50

# Override fallback local UDP gameplay port (default: 47334)
.\nethernet-client.exe -local-udp-port 47334

# Override primary IP rewritten in signaling
.\nethernet-client.exe -base-ip 51.222.142.179
```

**Linux (Bash):**
```bash
# Forward a 2nd Bedrock or Geyser server listening on local port 19134
nethernet-client -local-http 127.0.0.1:19134

# Force a specific local LAN IP for UDP forwarding
nethernet-client -local-udp-ip 192.168.1.50

# Override fallback local UDP gameplay port (default: 47334)
nethernet-client -local-udp-port 47334

# Override primary IP rewritten in signaling
nethernet-client -base-ip 51.222.142.179
```

---

## 6. Token Management (`-token` / `-reset-token`)

When `-token` is not passed, `nethernet-client` checks in this exact order:
1. **`bedrocknode-token.txt` in the same folder as the binary** (checked first — ideal for Windows Task Scheduler and multi-server folders).
2. **Global user config folder:**
   * **Windows:** `%AppData%\bedrocknode-tunnel\bedrocknode-token.txt`
   * **Linux:** `~/.config/bedrocknode-tunnel/bedrocknode-token.txt`

**Windows (PowerShell):**
```powershell
# Wipe saved token files and claim a fresh token in browser
.\nethernet-client.exe -reset-token

# Run with an explicit token
.\nethernet-client.exe -token YOUR_TOKEN_HERE

# Open the saved token folder in File Explorer
explorer "$env:APPDATA\bedrocknode-tunnel"
```

**Linux (Bash):**
```bash
# Wipe saved token files and claim a fresh token in browser
nethernet-client -reset-token

# Run with an explicit token
nethernet-client -token YOUR_TOKEN_HERE

# View saved token folder
ls -la ~/.config/bedrocknode-tunnel/
```

---

## 7. Linux Background Service (`systemd`)

Claim your tunnel once interactively (`nethernet-client`) before enabling the background service:

```bash
# Start in the background AND auto-start on boot (recommended)
systemctl --user enable --now bedrocknode-tunnel

# Keep running after you close SSH (essential on headless Linux / Raspberry Pi / OMV)
sudo loginctl enable-linger $USER

# Check service status
systemctl --user status bedrocknode-tunnel

# Restart or stop the background tunnel
systemctl --user restart bedrocknode-tunnel
systemctl --user stop bedrocknode-tunnel

# Watch live background logs (Ctrl+C to exit logs)
journalctl --user -u bedrocknode-tunnel -f

# Disable auto-start on boot
systemctl --user disable --now bedrocknode-tunnel
```

---

## 8. Automation / GUI Wrapper Mode (`-json` & `-handshake-json`)

**Windows (PowerShell):**
```powershell
# Stream machine-readable JSON events to stdout
.\nethernet-client.exe -json -node CHI

# Pass startup config as JSON (PowerShell uses single quotes around escaped double quotes)
.\nethernet-client.exe -handshake-json '{\"token\":\"YOUR_TOKEN\",\"node\":\"CHI\",\"local_http\":\"127.0.0.1:19132\"}'
```

**Linux (Bash):**
```bash
# Stream machine-readable JSON events to stdout
nethernet-client -json -node CHI

# Pass startup config as JSON
nethernet-client -handshake-json '{"token":"YOUR_TOKEN","node":"CHI","local_http":"127.0.0.1:19132"}'
```

---

## 9. Complete Flag Summary (All 16 Flags)

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-node <code\|host>` | *(auto)* | Regional hub (`US`, `CHI`, `TX`, `CALI`, `UK`, `BR`, `ASIA`, `OC`) or custom VPS domain/IP. |
| `-nodes <list\|all>` | *(empty)* | Connect to multiple hubs at once (Global Pro), e.g. `-nodes US,CHI,TX` or `-nodes all`. |
| `-control <host:port>` | *(auto)* | Explicit VPS control address (auto-detected across hubs if empty). |
| `-web <url>` | `https://bedrocknode.net` | Dashboard URL used for claim links and version checks. |
| `-token <token>` | *(saved/claim)* | Tunnel token (leave empty for saved token or browser claim). |
| `-reset-token` | `false` | Delete saved token files and claim a new tunnel token. |
| `-local-http <host:port>` | `127.0.0.1:19132` | Local Bedrock / Geyser TCP signaling target. |
| `-local-udp-ip <ip>` | *(auto LAN IP)* | Local LAN IP for Bedrock/Geyser UDP forwarding. |
| `-local-udp-port <port>` | `47334` | Fallback local UDP gameplay port. |
| `-base-ip <ip>` | *(auto)* | Optional primary IP to rewrite in signaling. |
| `-doctor` | `false` | Run local + hub diagnostics and export a redacted report file. |
| `-check-bds <path\|auto>` | *(empty)* | Inspect Bedrock `server.properties` or Geyser `config.yml` for NetherNet issues. |
| `-doctor-out <file>` | `bedrocknode-doctor-<port>.txt` | Custom output file path for `-doctor`. |
| `-json` | `false` | Emit machine-readable JSON events to stdout. |
| `-handshake-json <json>` | *(empty)* | Startup config JSON payload (`token`, `node`, `control`, `web`, `local_http`, `local_udp_ip`, `local_udp_port`); implies `-json`. |
| `-version` | `false` | Print client version and exit. |

---

## 10. Troubleshooting Quick Fixes

* **`UNREACHABLE` (`Local TCP <addr> not responding`):**
  Your Bedrock or Geyser server is stopped, still booting, or on a different port than `127.0.0.1:19132`. Start the server or pass `-local-http 127.0.0.1:<port>`.
* **Red `UDP WARNING` ("Door Error"):**
  Bedrock/Geyser isn't replying on the expected local UDP port. Run `nethernet-client -check-bds auto` to check `server-udp-ports` in `server.properties` (or Geyser `config.yml`). On Crafty/Docker, verify both TCP and UDP gameplay ports are mapped to the container.
* **`ALREADY_ACTIVE` (Standing By):**
  Another copy of `nethernet-client` is already online with that token. Close the other instance, or run `nethernet-client` alone to attach to it.
* **Linux "Text file busy" during manual update:**
  ```bash
  systemctl --user stop bedrocknode-tunnel.service 2>/dev/null; killall nethernet-client 2>/dev/null
  ```
* **Interrupted `dpkg` / `.deb` install on Debian/Ubuntu:**
  ```bash
  sudo dpkg --remove --force-remove-reinstreq bedrocknode-tunnel 2>/dev/null
  ```
* **Asking for help in Discord:**
  Run `.\nethernet-client.exe -doctor -check-bds auto` (Windows) or `nethernet-client -doctor -check-bds auto` (Linux) and upload the generated `bedrocknode-doctor-*.txt` file.