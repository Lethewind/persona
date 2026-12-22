#!/bin/sh
# Fake adb for persona-adb unit tests. Behavior is driven by FAKE_UI_MODE
# (menu|nomenu) and FAKE_ADB_FAIL (1 makes shell exit 1).
case "$1" in
  version)
    echo "Android Debug Bridge version 1.0.41"
    exit 0 ;;
  devices)
    printf 'List of devices attached\n'
    printf 'emulator-5554\tdevice product:sdk_gphone64_arm64 model:Pixel_Test device:emu64a transport_id:1\n'
    printf '10.0.0.5:37123\tdevice product:xiaomi model:Mi_Test device:umi transport_id:2\n'
    exit 0 ;;
  disconnect)
    echo "disconnected everything"
    exit 0 ;;
  mdns)
    if [ "$2" = "services" ]; then
      printf 'List of discovered mdns services\n'
      printf 'adb-FAKE1234._adb-tls-connect._tcp\t_adb-tls-connect._tcp\t10.254.72.195:37123\n'
      printf 'adb-OLD5678._adb-tls-pairing._tcp\t_adb-tls-pairing._tcp\t10.254.72.195:39999\n'
    fi
    exit 0 ;;
esac

# Strip optional -s <serial>.
if [ "$1" = "-s" ]; then
  shift 2
fi

case "$1" in
  exec-out)
    if [ "$2" = "screencap" ]; then
      # Minimal valid 1x1 PNG.
      printf '\211PNG\r\n\032\n\000\000\000\rIHDR\000\000\000\001\000\000\000\001\010\006\000\000\000\037\025\304\219\000\000\000\nIDATx\234c\000\001\000\000\005\000\001\r\n-\264\000\000\000\000IEND\256B`\202'
      exit 0
    fi ;;
  shell)
    shift
    cmd="$*"
    case "$cmd" in
      *"uiautomator dump"*)
        echo "UI hierchary dumped to: /sdcard/persona-adb-ui.xml"
        exit 0 ;;
      *"cat /sdcard/persona-adb-ui.xml"*)
        if [ "$FAKE_UI_MODE" = "nomenu" ]; then
          printf '%s' '<hierarchy><node text="复制" bounds="[0,0][10,10]"/></hierarchy>'
        else
          printf '%s' '<?xml version="1.0"?><hierarchy><node text="全选" bounds="[100,1700][200,1760]"/><node text="粘贴" bounds="[220,1700][320,1760]"/></hierarchy>'
        fi
        exit 0 ;;
      *"pm list packages com.android.adbkeyboard"*)
        if [ "$FAKE_KB_MISSING" != "1" ]; then
          echo "package:com.android.adbkeyboard"
        fi
        exit 0 ;;
      *"cmd clipboard set"*)
        if [ "$FAKE_CLIPBOARD_UNSUPPORTED" = "1" ]; then
          echo "No shell command implementation." >&2
          exit 0
        fi
        echo "clipboard set"
        exit 0 ;;
      *"input tap"*|*"input swipe"*|*"input keyevent"*)
        echo "ok"
        exit 0 ;;
      *"am broadcast"*)
        echo "Broadcast completed: result=0"
        exit 0 ;;
      *"pm uninstall"*)
        echo "Success"
        exit 0 ;;
    esac
    if [ "$FAKE_ADB_FAIL" = "1" ]; then
      echo "forced failure: $cmd" >&2
      exit 1
    fi
    echo "unhandled shell command: $cmd" >&2
    exit 1 ;;
esac
exit 0
