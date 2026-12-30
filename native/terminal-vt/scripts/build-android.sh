#!/usr/bin/env bash
# Build, strip and verify the Persona Terminal VT JNI libraries with the pinned NDK.
set -euo pipefail

SCRIPTS=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$SCRIPTS/common.sh"

fail() { printf 'persona-terminal-vt-android: FAIL %s\n' "$*" >&2; exit 1; }
[[ $# -le 3 ]] || fail "usage: $0 [output_dir] [symbols_dir] [reports_dir]"

NDK_VERSION=$(vt_manifest android.version)
API=$(vt_manifest android.api)
SDK=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}
if [[ -z $SDK && $(uname -s) == Darwin ]]; then
  SDK="$HOME/Library/Android/sdk"
fi
NDK=${ANDROID_NDK_HOME:-${ANDROID_NDK_ROOT:-${SDK:+$SDK/ndk/$NDK_VERSION}}}
[[ -d $NDK ]] || fail "install NDK $NDK_VERSION and set ANDROID_HOME or ANDROID_NDK_HOME"
NDK=$(cd "$NDK" && pwd -P)
[[ -f $NDK/source.properties ]] || fail "missing NDK source.properties"
revision=$(sed -n 's/^Pkg.Revision = //p' "$NDK/source.properties")
[[ $revision == "$NDK_VERSION" ]] || fail "expected NDK $NDK_VERSION, found $revision"

exe=
case $(uname -s) in
  Darwin) ndk_host=darwin-x86_64 ;;
  Linux) ndk_host=linux-x86_64 ;;
  MINGW*|MSYS*) ndk_host=windows-x86_64; exe=.exe ;; # Git Bash on Windows
  *) fail "unsupported NDK host $(uname -s)" ;;
esac
LLVM="$NDK/toolchains/llvm/prebuilt/$ndk_host/bin"
for tool in llvm-readelf llvm-strip; do
  [[ -x $LLVM/$tool$exe ]] || fail "NDK tool missing: $LLVM/$tool$exe"
done
# Runs the NDK's clang for a <triple><api> such as aarch64-linux-android30 with the remaining arguments. The Windows
# NDK's per-target wrappers are .cmd scripts, so there it runs clang.exe with the --target they add.
ndk_clang() {
  local triple=$1
  shift
  if [[ $ndk_host == windows-x86_64 ]]; then
    "$LLVM/clang.exe" --target="$triple" "$@"
  else
    "$LLVM/$triple-clang" "$@"
  fi
}
export ANDROID_NDK_HOME="$NDK"

read -r -a ABIS <<< "${PERSONA_ANDROID_ABIS:-arm64-v8a x86_64}"
[[ ${#ABIS[@]} -gt 0 ]] || fail "no ABI selected"
targets=()
for abi in "${ABIS[@]}"; do
  case $abi in
    arm64-v8a) target=aarch64-linux-android ;;
    x86_64) target=x86_64-linux-android ;;
    *) fail "unsupported ABI $abi (supported: arm64-v8a x86_64)" ;;
  esac
  [[ -x $LLVM/$target$API-clang || ( -f $LLVM/$target$API-clang.cmd && -x $LLVM/clang.exe ) ]] ||
    fail "missing NDK clang for $abi (API $API)"
  targets+=("$target")
done
if [[ ${#ABIS[@]} -gt 2 || ${ABIS[0]} == "${ABIS[1]:-}" ]]; then
  fail "each ABI may be selected only once"
fi

vt_init
OUTPUT=${1:-"$VT_BUILD_DIR/android"}
SYMBOLS=${2:-"$VT_BUILD_DIR/android-symbols"}
REPORTS=${3:-"$VT_BUILD_DIR/android-reports"}
mkdir -p "$OUTPUT" "$SYMBOLS" "$REPORTS"
OUTPUT=$(cd "$OUTPUT" && pwd -P)
SYMBOLS=$(cd "$SYMBOLS" && pwd -P)
REPORTS=$(cd "$REPORTS" && pwd -P)
[[ $OUTPUT != "$SYMBOLS" && $OUTPUT != "$REPORTS" && $SYMBOLS != "$REPORTS" ]] ||
  fail "packaged libraries, symbols and reports need distinct output roots"

LIBRARY=libpersona_terminal_vt.so
# Build Ghostty static archives concurrently when multiple ABIs are requested and jobs > 2 on high-core hosts.
# Each ABI builds in its own temporary subdirectory and publishes through build_support.py's cache lock.
archives=()
jobs_setting=${PERSONA_TERMINAL_VT_JOBS:-2}
if [[ ${#ABIS[@]} -gt 1 && $jobs_setting =~ ^[0-9]+$ && $jobs_setting -gt 2 ]]; then
  archive_pids=()
  archive_files=()
  per_abi_jobs=$(( (jobs_setting + ${#ABIS[@]} - 1) / ${#ABIS[@]} ))
  for index in "${!ABIS[@]}"; do
    abi=${ABIS[$index]}
    target=${targets[$index]}
    printf 'persona-terminal-vt-android: building %s (NDK %s, API %s)\n' "$abi" "$NDK_VERSION" "$API"
    out_file="$VT_TMP/archive-$abi.path"
    archive_files+=("$out_file")
    (
      export PERSONA_TERMINAL_VT_JOBS="$per_abi_jobs"
      vt_build "$target.$API" false > "$out_file"
    ) &
    archive_pids+=("$!")
  done
  archive_failed=0
  for index in "${!archive_pids[@]}"; do
    if ! wait "${archive_pids[$index]}"; then
      archive_failed=1
    fi
  done
  [[ $archive_failed -eq 0 ]] || fail "Ghostty VT archive build failed"
  for out_file in "${archive_files[@]}"; do
    archives+=("$(cat "$out_file")")
  done
else
  for index in "${!ABIS[@]}"; do
    abi=${ABIS[$index]}
    target=${targets[$index]}
    printf 'persona-terminal-vt-android: building %s (NDK %s, API %s)\n' "$abi" "$NDK_VERSION" "$API"
    # Retain Ghostty and wrapper symbols in the raw ELF. Strip only the packaged copy.
    archives+=("$(vt_build "$target.$API" false)")
  done
fi

for index in "${!ABIS[@]}"; do
  abi=${ABIS[$index]}
  target=${targets[$index]}
  archive=${archives[$index]}
  raw="$VT_TMP/symbols/$abi/$LIBRARY"
  stripped="$VT_TMP/jni/$abi/$LIBRARY"
  mkdir -p "$(dirname "$raw")" "$(dirname "$stripped")"
  ndk_clang "$target$API" -std=c11 -Wall -Wextra -Werror -Os -g -fPIC -fvisibility=hidden \
    -ffunction-sections -fdata-sections -shared -pthread -I"$VT_SOURCE/include" -I"$VT_ROOT/c" \
    "$VT_ROOT/c/persona_terminal_vt.c" "$VT_ROOT/jni/persona_terminal_vt_jni.c" "$archive" \
    -Wl,-z,max-page-size=16384,--no-undefined,--gc-sections,--exclude-libs,ALL \
    -Wl,-soname,"$LIBRARY" -lm -o "$raw"
  "$LLVM/llvm-strip$exe" --strip-unneeded -o "$stripped" "$raw"
  python3 -I "$SCRIPTS/check-elf-allocator.py" --readelf "$LLVM/llvm-readelf$exe" --libc libc.so \
    --archive "$archive" --library "$raw" --library "$stripped"
done

# Validate all requested ABIs before publishing any of the outputs.
python3 -I "$SCRIPTS/android-package-report.py" --readelf "$LLVM/llvm-readelf$exe" --native "$VT_TMP/jni" \
  --symbols "$VT_TMP/symbols" --output "$VT_TMP/reports" --ndk "$NDK_VERSION" --api "$API" "${ABIS[@]}"
for abi in arm64-v8a x86_64; do
  if [[ -f $VT_TMP/jni/$abi/$LIBRARY ]]; then
    mkdir -p "$OUTPUT/$abi" "$SYMBOLS/$abi"
    cp "$VT_TMP/jni/$abi/$LIBRARY" "$OUTPUT/$abi/$LIBRARY"
    cp "$VT_TMP/symbols/$abi/$LIBRARY" "$SYMBOLS/$abi/$LIBRARY"
    cp "$VT_TMP/reports/$abi-readelf.txt" "$VT_TMP/reports/$abi-readelf-unstripped.txt" "$REPORTS/"
  else
    # A subset build must not leave a library for an earlier ABI in the packaging directory.
    rm -f "$OUTPUT/$abi/$LIBRARY" "$SYMBOLS/$abi/$LIBRARY" \
      "$REPORTS/$abi-readelf.txt" "$REPORTS/$abi-readelf-unstripped.txt"
  fi
done
cp "$VT_TMP/reports/abi-sizes.json" "$REPORTS/"
printf 'persona-terminal-vt-android: PASS (%s); report %s/abi-sizes.json\n' "${ABIS[*]}" "$REPORTS"
