# QuestCall

> **Zero-config peer-to-peer walkie-talkie, encrypted Yggdrasil mesh, RetroArch Netplay tunnel, and Telegram relay for Linux gaming handhelds.**
> Website: [questcall.online](https://questcall.online) · Release `v0.3.0` · PortMaster Ready-to-Run (`aarch64`, `CGO_ENABLED=0`)

![QuestCall](portmaster/screenshot.png)

QuestCall turns Linux retro handhelds into a kid-friendly push-to-talk communicator and instant friend-to-friend Netplay bridge—built as a single static Go binary with zero desktop bloat.

## Screenshots (Powkiddy X55 · ROCKNIX)

| Main HUD & Unread Badges | D-Pad Voice Clip Menu |
| :---: | :---: |
| ![Main HUD & Unread Badges](docs/assets/screenshot.png) | ![D-Pad Voice Clip Menu](docs/assets/clips-preview.png) |
| **Push-to-Talk Live Equalizer** | **RetroArch Netplay Tunnel** |
| ![Push-to-Talk Live Equalizer](docs/assets/talking-preview.png) | ![RetroArch Netplay Tunnel](docs/assets/netplay-preview.png) |
| **On-Device QR Admin Setup** | |
| ![On-Device QR Admin Setup](docs/assets/setup-preview.png) | |

## Key Features

- **Zero-Config P2P Voice Messaging:** Embedded [Yggdrasil](https://yggdrasil-network.github.io/) (`0200::/7` IPv6) node with persistent Ed25519 identity (`device_key.json`), end-to-end encrypted chunked voice delivery, and instant `LAN` / `MESH` presence badges.
- **Per-Contact Bounded Voice Cache (10 Clips):** Keeps up to the latest 10 received voice clips per contact with automatic FIFO eviction and file cleanup, D-pad **`UP` / `DOWN`** menu-style clip scrolling (with **`LB` / `RB`** as optional quick shortcuts), and non-interrupting playback when switching contacts or receiving new messages.
- **Admin Opt-In Group Voice Channel (`group_chat_enabled`):** Off by default; configurable in Admin Setup (`/api/config`) to fan out `GROUP` voice clips directly over encrypted Yggdrasil to selected paired handhelds (no central server, strict Ed25519 allowlisting on receive, and a dedicated 10-clip group cache showing sender names).
- **Automatic Local Wi-Fi Discovery:** UDP multicast/broadcast LAN peering (`239.255.77.77:55436`) discovers nearby handhelds on the same Wi-Fi automatically and supports 4-digit PIN pairing.
- **RetroArch Netplay Tunnel (`127.0.0.1:55435`):** Press **`Y`** on any online handheld friend to spin up a local TCP + UDP encrypted tunnel over the mesh so two devices can connect in RetroArch Netplay without port forwarding or router configuration.
- **Optional Telegram Bot Relay Fallback:** Optionally link family members via Telegram (`@BotFather`) when off-mesh; QuestCall atomically queues outgoing voice notes offline. *(Note: Direct handheld-to-handheld traffic uses the end-to-end encrypted Yggdrasil mesh; Telegram Bot API fallback is a cloud relay and is not end-to-end encrypted.)*
- **On-Demand QR Admin Setup:** Scan the on-screen QR code with any phone browser (`http://<device-ip>:8080`) for the 4-step **Admin Setup** UI with mobile one-tap **Share** for `questcall://pair/...` invites and full Mesh IPv6 display. The HTTP listener runs only while Admin Setup mode is active and shuts down automatically after idle timeout.
- **Handheld-Native Display & Input:** Direct Linux Wayland (`wl_shm` + `xdg-shell`), framebuffer (`/dev/fb0`), and raw `evdev` gamepad support with automatic `1280x720` (16:9) and `640x480` (4:3) responsive layouts.

## Security & Privacy

- Direct Yggdrasil voice and RetroArch Netplay connections strictly reject any Ed25519 public key not explicitly paired in your contacts list.
- `device_key.json`, `config.json`, and `contacts.json` are stored atomically with `0600` permissions inside `0700` directories.
- Cleartext LAN UDP discovery beacons omit the configured display name (`QuestCall-XXXX`) unless explicitly opted in via **Admin Setup** (`broadcast_lan_name: true`).

## Supported Platforms

QuestCall compiles statically (`CGO_ENABLED=0`) for `linux/arm64` (`aarch64`) and ships with standard PortMaster detection for:

- **ROCKNIX**
- **ArkOS**
- **muOS**
- **KNULLI**
- **AmberELEC**

> **Microphone & Headset Note:** Many Linux retro handhelds do not include a built-in microphone. Check whether your device has onboard mic hardware or plug in a **3.5mm TRRS headset or USB-C microphone** for push-to-talk voice recording.

## Quick Start (PortMaster Ready-to-Run)

1. Download `questcall-portmaster-rtr.zip` from the [GitHub Releases](https://github.com/Is0cre/questcall/releases) page.
2. Install via **PortMaster** (or extract `QuestCall.sh` and `questcall/` into your handheld's `ports/` directory).
3. Launch **QuestCall** from **Ports**.
4. On first launch (or anytime by pressing **`SELECT`**), scan the on-screen QR code with your phone to open **Admin Setup** (`http://<device-ip>:8080`):
   1. **Device Profile** — Set the handheld's display name and choose a 16-bit pixel avatar.
   2. **Telegram Link** *(optional)* — Paste a `@BotFather` bot token, tap **Listen for /start**, and send `/start` from a family member's phone to auto-discover their `chat_id`.
   3. **Pair a Friend's Handheld** — Pair automatically on the same Wi-Fi using the 4-digit PIN, or tap **Share** to send/paste a remote `questcall://pair/...` invite link.
   4. **Group Voice Channel (Opt-In)** — Optionally enable `group_chat_enabled` and choose which paired handheld friends may exchange direct Yggdrasil group voice clips.

## Controls

| Button | Action |
| :--- | :--- |
| **D-Pad Left / Right** | Select contact or `GROUP` channel |
| **D-Pad Up / Down** | Open & scroll cached voice clip menu (last 10 clips; `LB` / `RB` optional shortcut) |
| **Hold A** | Record & send push-to-talk voice message (live PCM equalizer) |
| **Press B** | Play highlighted menu clip, or oldest unread (then selected) incoming clip |
| **Press Y** | Toggle RetroArch Netplay tunnel (`127.0.0.1:55435`) for selected peer |
| **Press SELECT** | Toggle QR **Admin Setup** overlay |
| **Press START** | Go back to games & keep QuestCall running in the background (`--daemon` with incoming message chimes) |
| **SELECT + START** | Quit QuestCall completely |

## Headless Background Daemon (`--daemon`)

Run QuestCall with `--daemon` to keep Yggdrasil mesh peering, incoming voice/group message caching, and the RetroArch Netplay tunnel (`127.0.0.1:55435`) active while playing games or when the handheld UI is closed—without opening a Wayland/SDL2/framebuffer window or claiming `evdev` gamepad devices.

```bash
# Host / relay mode (receives P2P voice notes & forwards incoming RetroArch Netplay to 127.0.0.1:55435)
questcall --daemon \
  --config /storage/.config/questcall/config.json \
  --contacts /storage/.config/questcall/contacts.json \
  --data-dir /storage/.config/questcall/data

# Optional: pre-bind client-side RetroArch Netplay listener (127.0.0.1:55435) to a paired peer
questcall --daemon --netplay-peer "Alex" \
  --config /storage/.config/questcall/config.json \
  --contacts /storage/.config/questcall/contacts.json \
  --data-dir /storage/.config/questcall/data
```

- **Seamless Background Switching (`START`):** Pressing **`START`** in the QuestCall UI returns to EmulationStation/ROCKNIX and automatically launches a detached `--daemon` (`<data-dir>/daemon.log`) that continues listening for P2P/Telegram voice messages with an audible notification chime. Re-opening QuestCall from **Ports** automatically hands the `--data-dir` lock back to the foreground UI.
- **Single-Instance Data Lock (`questcall.lock`):** Both the foreground UI and `--daemon` acquire an exclusive lock inside `--data-dir` (`0700` directory, `0600` lock and state files) so two processes never corrupt `inbox.json` or `config.json`.
- **Graceful Shutdown:** Sending `SIGINT` or `SIGTERM` cleanly stops background workers, shuts down the Yggdrasil node and Netplay tunnel, and releases `questcall.lock`.

### Sample `systemd` Unit (ROCKNIX / Embedded Linux)

Save to `/storage/.config/system.d/questcall.service` on ROCKNIX (or `/etc/systemd/system/questcall.service` on standard Linux):

```ini
[Unit]
Description=QuestCall Headless Yggdrasil Mesh & Netplay Daemon
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/storage/roms/ports/questcall/questcall --daemon --config /storage/roms/ports/questcall/conf/config.json --contacts /storage/roms/ports/questcall/conf/contacts.json --data-dir /storage/roms/ports/questcall/data
Restart=on-failure
RestartSec=5
KillSignal=SIGTERM
TimeoutStopSec=10

[Install]
WantedBy=multi-user.target
```

Enable and start the service:

```bash
systemctl daemon-reload
systemctl enable --now questcall.service
```

## Building from Source

Requires Go **1.24+** (and SDL2 development headers only if building the optional desktop preview binary `build-host`).

```bash
# Run all unit tests
make test

# Cross-compile static aarch64 binary (CGO_ENABLED=0)
make build-arm64

# Package dist/questcall-portmaster-rtr.zip
make package-portmaster

# Optional: run self-test + generate preview PNGs via qemu-aarch64
make test-qemu

# Optional: build & launch desktop SDL2 preview
make run-host
```

## Support QuestCall

If QuestCall brings joy to your handhelds or family retro sessions, you can support ongoing development cleanly with zero bloat or tracking via GitHub Sponsors:

- **GitHub Sponsors:** [github.com/sponsors/Is0cre](https://github.com/sponsors/Is0cre)

## License

QuestCall is free, open-source software licensed under the **GNU General Public License v3.0** ([`LICENSE`](LICENSE)).
