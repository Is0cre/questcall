#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN_PATH="${1:-${ROOT_DIR}/build/questcall-arm64}"
PM_DIR="${ROOT_DIR}/portmaster"
DIST_DIR="${ROOT_DIR}/dist"
STAGE_DIR="${ROOT_DIR}/build/stage-portmaster-rtr"
OUT_ZIP="${DIST_DIR}/questcall-portmaster-rtr.zip"

if [[ ! -f "${BIN_PATH}" ]]; then
  echo "ERROR: arm64 binary not found at ${BIN_PATH}. Run 'make build-arm64' first." >&2
  exit 1
fi

for f in port.json gameinfo.xml QuestCall.sh cover.png screenshot.png; do
  if [[ ! -f "${PM_DIR}/${f}" ]]; then
    echo "ERROR: Missing PortMaster asset: ${PM_DIR}/${f}" >&2
    exit 1
  fi
done

rm -rf "${STAGE_DIR}"
mkdir -p "${DIST_DIR}" "${STAGE_DIR}/questcall/conf" "${STAGE_DIR}/questcall/data" "${STAGE_DIR}/questcall/bg"

install -m 0755 "${PM_DIR}/QuestCall.sh" "${STAGE_DIR}/QuestCall.sh"
install -m 0755 "${BIN_PATH}" "${STAGE_DIR}/questcall/questcall"
cp -f "${PM_DIR}/port.json" "${STAGE_DIR}/questcall/port.json"
cp -f "${PM_DIR}/gameinfo.xml" "${STAGE_DIR}/questcall/gameinfo.xml"
cp -f "${PM_DIR}/cover.png" "${STAGE_DIR}/questcall/cover.png"
cp -f "${PM_DIR}/screenshot.png" "${STAGE_DIR}/questcall/screenshot.png"

cat >"${STAGE_DIR}/questcall/README.txt" <<'EOF'
QuestCall v0.3.0 (questcall.online) - PortMaster Ready-to-Run (aarch64)
=========================================================================
1. Copy QuestCall.sh and the questcall/ directory into your Ports folder
   (or install questcall-portmaster-rtr.zip directly with PortMaster).
2. Launch QuestCall from Ports.
3. On first boot (or by pressing Select), scan the on-screen QR code with your phone
   (or browse to http://<device-ip>:8080) to:
   - Set your child's display name & pixel avatar
   - Connect a Telegram bot via @BotFather + one-click /start capture
   - Pair nearby Wi-Fi handhelds (4-digit PIN) or remote friends (questcall://pair link)
   - Optionally enable the Group Voice Channel (direct Yggdrasil fan-out)

Controls:
  D-Pad Left/Right : Select contact or GROUP channel
  D-Pad Up/Down    : Open & scroll voice clip menu (last 10 clips; LB/RB shortcut)
  Hold A           : Talk (P2P voice over Yggdrasil, Telegram fallback for 1-to-1)
  Press B          : Play highlighted clip, or oldest unread (then selected) message
  Press Y          : Activate RetroArch Netplay tunnel (127.0.0.1:55435)
  Press Select     : Open / close QR Admin Setup screen
  Press Start      : Go back to games & keep QuestCall running in background (with chime)
  Select + Start   : Quit completely
EOF

rm -f "${OUT_ZIP}"
if command -v 7z >/dev/null 2>&1; then
  (cd "${STAGE_DIR}" && 7z a -tzip -mx=9 "${OUT_ZIP}" QuestCall.sh questcall >/dev/null)
else
  (cd "${STAGE_DIR}" && zip -r -9 "${OUT_ZIP}" QuestCall.sh questcall >/dev/null)
fi

echo "Packaged PortMaster RTR archive:"
ls -lh "${OUT_ZIP}"
