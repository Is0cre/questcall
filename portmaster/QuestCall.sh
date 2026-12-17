#!/bin/bash
XDG_DATA_HOME=${XDG_DATA_HOME:-$HOME/.local/share}

if [ -d "/opt/system/Tools/PortMaster/" ]; then
  controlfolder="/opt/system/Tools/PortMaster"
elif [ -d "/opt/tools/PortMaster/" ]; then
  controlfolder="/opt/tools/PortMaster"
elif [ -d "/roms/ports/PortMaster/" ]; then
  controlfolder="/roms/ports/PortMaster"
elif [ -d "/roms2/ports/PortMaster/" ]; then
  controlfolder="/roms2/ports/PortMaster"
elif [ -d "/mnt/mmc/MUOS/PortMaster/" ]; then
  controlfolder="/mnt/mmc/MUOS/PortMaster"
elif [ -d "/storage/roms/ports/PortMaster/" ]; then
  controlfolder="/storage/roms/ports/PortMaster"
elif [ -d "/userdata/roms/ports/PortMaster/" ]; then
  controlfolder="/userdata/roms/ports/PortMaster"
else
  controlfolder="/roms/ports/PortMaster"
fi

if [ -f "${controlfolder}/control.txt" ]; then
  . "${controlfolder}/control.txt"
fi
[ -f "${controlfolder}/mod_${CFW_NAME:-}.txt" ] && . "${controlfolder}/mod_${CFW_NAME}.txt"
command -v get_controls >/dev/null 2>&1 && get_controls

SCRIPT_DIR="$(cd "$(dirname "${0}")" && pwd)"
if [ -n "${directory:-}" ] && [ -d "/${directory#/}/ports/questcall" ]; then
  GAMEDIR="/${directory#/}/ports/questcall"
else
  GAMEDIR="${SCRIPT_DIR}/questcall"
fi

CONFDIR="${GAMEDIR}/conf"
DATADIR="${GAMEDIR}/data"
BGDIR="${GAMEDIR}/bg"
mkdir -p "${CONFDIR}" "${DATADIR}" "${BGDIR}"

export HOME="${HOME:-/storage}"
if [ -z "${WAYLAND_DISPLAY:-}" ] && [ -S "/var/run/0-runtime-dir/wayland-1" ]; then
  export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/var/run/0-runtime-dir}"
  export WAYLAND_DISPLAY="wayland-1"
fi

cd "${GAMEDIR}" || exit 1
: > "${GAMEDIR}/log.txt"
exec > >(tee -a "${GAMEDIR}/log.txt") 2>&1

command -v pm_platform_helper >/dev/null 2>&1 && pm_platform_helper "${GAMEDIR}/questcall" || true

"${GAMEDIR}/questcall" \
  --config "${CONFDIR}/config.json" \
  --contacts "${CONFDIR}/contacts.json" \
  --data-dir "${DATADIR}" \
  --bg-dir "${BGDIR}"

command -v pm_finish >/dev/null 2>&1 && pm_finish || true
