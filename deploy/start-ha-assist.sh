#!/bin/sh
# Pure-/data autostart script for DingDong mini2 (2019 Slot B / Samsung 128 MiB NAND)
# Triggered automatically by stock /usr/bin/dingdong via /data/custom-exe-pro
# once Wi-Fi connects using WifiConfig in /data/dingdong/etc/appconfig.json.

# 1. Escape dingdong.service cgroup so stopping vendor services never kills us or ha-assist
if [ -w /sys/fs/cgroup/systemd/cgroup.procs ]; then
  echo $$ > /sys/fs/cgroup/systemd/cgroup.procs 2>/dev/null || true
fi
if [ -w /sys/fs/cgroup/cpu,cpuacct/cgroup.procs ]; then
  echo $$ > /sys/fs/cgroup/cpu,cpuacct/cgroup.procs 2>/dev/null || true
fi
trap '' HUP TERM

# Give custom-exe-pro a moment to return cleanly
sleep 1

mount -o remount,noatime,compr=zlib /data 2>/dev/null || true

# 2. Stop vendor services to free RAM and release ALSA/LED/key devices
systemctl stop --no-block dingdong.service appmainprog.service 6627_btservice.service upgrade_app.service tcpdump.service stp_dump.service busybox-klogd.service busybox-syslog.service syslog.socket >/dev/null 2>&1 || true
sleep 1
killall -9 dingdong daemon.bin appmainprog btservice stp_dump klogd syslogd >/dev/null 2>&1 || true

# 3. Keep ADB reachable for recovery/maintenance
systemctl start --no-block android-tools-adbd >/dev/null 2>&1 || true

# 4. Ensure 2019 boot-hook prerequisite stays intact for future cold boots
mkdir -p /data/misc/bluedroid /data/misc/bluetooth
[ -f /data/misc/bluedroid/bt_stack.conf ] || touch /data/misc/bluedroid/bt_stack.conf

# 5. Enable 96 MiB ZRAM compressed swap
if [ -b /dev/zram0 ] && ! grep -q '^/dev/zram0 ' /proc/swaps 2>/dev/null; then
  echo 1 > /sys/block/zram0/reset 2>/dev/null || true
  echo 4 > /sys/block/zram0/max_comp_streams 2>/dev/null || true
  echo lzo > /sys/block/zram0/comp_algorithm 2>/dev/null || true
  echo 100663296 > /sys/block/zram0/disksize 2>/dev/null || true
  mkswap /dev/zram0 >/dev/null 2>&1 && swapon -p 100 /dev/zram0 >/dev/null 2>&1 || true
fi

# 6. Ensure Dropbear SSH is running on port 22
mkdir -p /data/etc/dropbear /data/root/.ssh
[ -f /data/etc/shadow ] && (grep -q ' /etc/shadow ' /proc/mounts || mount --bind /data/etc/shadow /etc/shadow)
if [ -x /data/usr/sbin/dropbear ]; then
  [ -s /data/etc/dropbear/dropbear_ed25519_host_key ] || /data/usr/sbin/dropbearkey -t ed25519 -f /data/etc/dropbear/dropbear_ed25519_host_key
  pidof dropbear >/dev/null 2>&1 || /data/usr/sbin/dropbear -r /data/etc/dropbear/dropbear_ed25519_host_key -B -p 22
fi

# 7. Ensure wpa_supplicant + wlan0 IPv4 are up
has_wifi() {
  wpa_cli -p /tmp/wpa_supplicant -i wlan0 status 2>/dev/null | grep -q 'wpa_state=COMPLETED' \
    && ip -4 addr show dev wlan0 2>/dev/null | grep -q 'inet '
}

if ! has_wifi; then
  if ! pidof wpa_supplicant >/dev/null 2>&1; then
    [ -r /data/etc/wpa_supplicant.conf ] && /usr/sbin/wpa_supplicant -B -Dnl80211 -iwlan0 -c/data/etc/wpa_supplicant.conf
  else
    wpa_cli -p /tmp/wpa_supplicant -i wlan0 enable_network 0 >/dev/null 2>&1 || true
    wpa_cli -p /tmp/wpa_supplicant -i wlan0 reassociate >/dev/null 2>&1 || true
  fi
  i=0
  while [ "$i" -lt 25 ]; do
    if wpa_cli -p /tmp/wpa_supplicant -i wlan0 status 2>/dev/null | grep -q 'wpa_state=COMPLETED'; then
      break
    fi
    sleep 1
    i=$((i + 1))
  done
  if ! ip -4 addr show dev wlan0 2>/dev/null | grep -q 'inet '; then
    /sbin/udhcpc -n -q -i wlan0 -s /usr/share/udhcpc/default.script >/dev/null 2>&1 || \
      /sbin/udhcpc -b -i wlan0 -s /usr/share/udhcpc/default.script >/dev/null 2>&1 || true
  fi
fi

# 8. Sync system clock from Home Assistant HTTP Date header (required for HTTPS TLS)
HA_URL="$(sed -n 's/.*"ha_url"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /data/opt/ha-assist.json 2>/dev/null | head -n 1)"
[ -n "$HA_URL" ] || HA_URL="http://homeassistant.local:8123"
i=0
synced=0
while [ "$i" -lt 20 ]; do
  hdr="$(curl -sI --connect-timeout 2 --max-time 3 "$HA_URL" 2>/dev/null | sed -n 's/^[Dd]ate: //p' | tr -d '\r')"
  if [ -n "$hdr" ]; then
    if date -s "$hdr" >/dev/null 2>&1; then
      echo "$(date) clock synced from HA: $hdr"
      synced=1
      break
    fi
    norm="$(echo "$hdr" | awk '{
      m["Jan"]="01"; m["Feb"]="02"; m["Mar"]="03"; m["Apr"]="04"; m["May"]="05"; m["Jun"]="06";
      m["Jul"]="07"; m["Aug"]="08"; m["Sep"]="09"; m["Oct"]="10"; m["Nov"]="11"; m["Dec"]="12";
      if (NF>=5 && ($4 in m)) printf "%s-%s-%02d %s", $5, m[$4], $3, $6
    }')"
    if [ -n "$norm" ] && date -u -s "$norm" >/dev/null 2>&1; then
      echo "$(date) clock synced (UTC fallback): $norm"
      synced=1
      break
    fi
  fi
  sleep 2
  i=$((i + 1))
done
[ "$synced" -eq 1 ] || echo "$(date) WARNING: clock not synced yet"

# 9. Launch ha-assist (inherits escaped root systemd cgroup)
killall ha-assist 2>/dev/null || true
sleep 0.5
nohup /data/opt/ha-assist run >/dev/null 2>&1 </dev/null &
echo "$(date) ha-assist launched (pid=$!)"
