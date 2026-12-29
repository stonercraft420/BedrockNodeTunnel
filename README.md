# ⚡ Bedrock Node Tunnel (Open-Source Client)

![Bedrock Node Tunnel](logo.jpg)

**Bedrock Node Tunnel** is a 100% open-source Minecraft Bedrock Dedicated Server (`transport=nethernet`, 1 TCP + 4 UDP) and GeyserMC Crossplay (1 TCP + 1 UDP) tunneling client with a **Raw UDP Fast-Lane**. Host your Bedrock server behind Starlink, CGNAT, or strict routers without WaterdogPE, port forwarding, or wiped player XUIDs/inventories.

* 🌐 **Get Your Free Tunnel & Ports:** [https://bedrocknode.net](https://bedrocknode.net)
* 💻 **Official Repository:** [https://github.com/stonercraft420/BedrockNodeTunnel](https://github.com/stonercraft420/BedrockNodeTunnel)
* 💬 **Community & Support Discord:** [https://discord.gg/Fcq2yCjQnV](https://discord.gg/Fcq2yCjQnV)

### 🛡️ Security & Privacy
* **Zero File or System Access:** Only forwards traffic between the Bedrock Node Tunnel regional hubs (`US`, `TX`, `CALI`, `UK`, `BR`, `ASIA`, `OC`, plus any future hubs auto-discovered via `/api/nodes`) and your local Minecraft server (`127.0.0.1:19132` + local WebRTC UDP ports).
* **Open Source & Reproducible:** Every release includes `SHA256SUMS` and can be self-compiled from `client.go` in 60 seconds.

> 🔒 **Security & Official Support Notice:** Always make sure your install URLs and downloads point to `stonercraft420/BedrockNodeTunnel`. We cannot verify, audit, or provide support for scripts or binaries hosted on third-party forks, which may fall behind on critical protocol updates.

---

## 🪟 Windows Quick Install / Update (PowerShell)

Run this one-liner in PowerShell to install or update `nethernet-client` to the latest release (preserves your saved token and region settings):

```powershell
irm https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.ps1 | iex
```

Or download `nethernet-client.exe` directly from [https://bedrocknode.net](https://bedrocknode.net) (or the [Releases](../../releases) tab) and double-click it.

### First-Time Setup
1. Run `nethernet-client` in PowerShell (or double-click `nethernet-client.exe`).
2. Click the **Claim Link** shown in the console to link the tunnel to your free account at [https://bedrocknode.net](https://bedrocknode.net).
3. Copy the 4 `server.properties` lines (or Geyser `config.yml` block) shown on your dashboard into your server and restart it.

---

## 🐧 Linux Quick Install / Update (Ubuntu, Debian, Arch, Raspberry Pi)

Install or update `nethernet-client` and set up the user-level `systemd` background service:

```bash
curl -fsSL https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.sh | bash
```

Update an existing installation:
```bash
curl -fsSL https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.sh | bash -s -- update
```

Run interactively to claim your tunnel or attach to a running background session:
```bash
~/.local/bin/nethernet-client
```

### Managing the Linux Background Service (`systemd`)
If you installed via `install.sh` or the `.deb` package, the client is configured as a user-level `systemd` service (`bedrocknode-tunnel.service`):

```bash
# Start in the background AND auto-start on boot (recommended):
systemctl --user enable --now bedrocknode-tunnel.service

# Keep running after closing SSH (important for headless Linux / VPS / Raspberry Pi):
sudo loginctl enable-linger $USER

# Check service status:
systemctl --user status bedrocknode-tunnel.service

# View live background logs (Ctrl + C to exit):
journalctl --user -u bedrocknode-tunnel.service -f

# Restart or stop the service:
systemctl --user restart bedrocknode-tunnel.service
systemctl --user stop bedrocknode-tunnel.service

# Attach to the live interactive dashboard while running in the background (Ctrl + C to detach):
nethernet-client
```

### Uninstall (Linux)
Remove the binary and service (keeps your saved token):
```bash
curl -fsSL https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.sh | bash -s -- uninstall
```

Remove everything including saved tokens and config:
```bash
curl -fsSL https://raw.githubusercontent.com/stonercraft420/BedrockNodeTunnel/main/install.sh | bash -s -- uninstall --purge-data
```

---

## 📦 Manual Installation (Packages & Standalone Binaries)

* **Debian / Ubuntu (`amd64`):**
  ```bash
  sudo apt install ./bedrocknode-tunnel_1.4.4_amd64.deb
  ```
* **Debian / Ubuntu / Raspberry Pi (`arm64`):**
  ```bash
  sudo apt install ./bedrocknode-tunnel_1.4.4_arm64.deb
  ```
* **Standalone Linux Binary (`amd64`):**
  ```bash
  sudo curl -fsSL https://github.com/stonercraft420/BedrockNodeTunnel/releases/latest/download/nethernet-client-linux-amd64 -o /usr/local/bin/nethernet-client && sudo chmod +x /usr/local/bin/nethernet-client
  ```
  *(Swap `amd64` for `arm64` on Raspberry Pi / ARM Linux servers.)*
* **Arch Linux / Manjaro:**
  Download `PKGBUILD` and `bedrocknode-tunnel-1.4.4.tar.gz` into the same folder and run:
  ```bash
  makepkg -si
  ```
* **Troubleshooting a Busy Binary on Linux:**
  If a manual install cannot overwrite the binary while it is running in the background, stop the user service and kill any existing process first:
  ```bash
  systemctl --user stop bedrocknode-tunnel.service 2>/dev/null; killall nethernet-client 2>/dev/null
  ```
  If `dpkg` was interrupted previously:
  ```bash
  sudo dpkg --remove --force-remove-reinstreq bedrocknode-tunnel 2>/dev/null
  ```

---

## ⚙️ Useful Client Flags

```bash
nethernet-client --help                       # Show all available flags
nethernet-client -version                     # Print installed version
nethernet-client -reset-token                 # Clear saved token and claim a new one
nethernet-client -node CALI                   # Connect to a specific hub (US, CHI, TX, CALI, UK, BR, ASIA, OC)
nethernet-client -nodes US,TX,CALI            # Connect to multiple hubs simultaneously
nethernet-client -nodes all                   # Connect to all active hubs
nethernet-client -local-http 127.0.0.1:19134  # Forward to a custom local Bedrock port
nethernet-client -check-bds auto              # Inspect Bedrock server.properties or Geyser config.yml
nethernet-client -doctor                      # Export redacted diagnostics report for support
```

* **Full Command Reference:** See [COMMANDS.md](COMMANDS.md) (or `COMMANDS.txt` in the release assets) for all 16 CLI flags, regional hub aliases, and BDS/Geyser examples.
* **Saved Token Priority:** Local folder next to `nethernet-client` (`bedrocknode-token.txt`, checked first — ideal for multi-region & Task Scheduler) → `~/.config/bedrocknode-tunnel/bedrocknode-token.txt` (Linux) or `%AppData%\bedrocknode-tunnel\bedrocknode-token.txt` (Windows).

---

## 🛠️ Build From Source

```bash
git clone https://github.com/stonercraft420/BedrockNodeTunnel.git
cd BedrockNodeTunnel
go build -ldflags "-s -w" -o nethernet-client client.go
```
