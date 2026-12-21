#!/usr/bin/env bash
# Release build of persona-screen for Windows, for scripts/release/publish.sh.
#
#   native/persona-screen/release.sh <out dir> [<os>/<arch> ...]
#
# Writes <out dir>/persona-screen-windows-amd64.exe. It needs cargo, the Rust target x86_64-pc-windows-gnu and the
# mingw-w64 linker (x86_64-w64-mingw32-gcc). A platform this computer cannot build is skipped with a "note:" line and
# the script exits 0: a release never waits for a missing helper toolchain. The last line is
# "SCREEN-RELEASE: <n> built, <m> skipped". The script exits 1 when a build that could run failed, and also when
# <out dir> cannot be created or entered, when the target directory is refused, when the build log path is unsafe, or
# when the built binary cannot be copied into <out dir>.
#
# Calling convention: the caller passes a neutral CARGO_TARGET_DIR or none at all, and must NOT swallow a non-zero
# exit. The existing helper call in scripts/release/publish.sh (native/iphone-bridge/release.sh) does neither: it
# passes a $HOME-based CARGO_TARGET_DIR and turns a non-zero exit into a "note:". Here a $HOME-based target directory
# is refused (below) and every failure exits 1, so copying that convention would refuse the build and then hide the
# refusal, dropping the Windows helper from the release without a word. A skip already exits 0 with its own "note:"
# line, so any non-zero exit is a real failure the caller must surface.
#
# A run that ends before the builds start (bad arguments, an unusable <out dir>) prints no SCREEN-RELEASE line at
# all. The caller must treat a missing summary line as a failure, never as "nothing to build".
#
# The build goes to CARGO_TARGET_DIR, or, when that is unset, to ${TMPDIR:-/tmp}/persona-screen-target-<uid>. The uid
# is the shell's own EUID (no external command), which keeps that default name ours in a temp directory that other
# users can write to. When that TMPDIR-derived default resolves inside $HOME or the checkout (a relative TMPDIR is read
# against the crate directory), the script does not fail on its own default: it falls back to
# /tmp/persona-screen-target-<uid>, which goes through the same checks as any other target directory. A target
# directory that already exists, the default, the fallback or one given in CARGO_TARGET_DIR, must be a real directory
# owned by the current user: a symlink, a file or another user's directory there is refused (exit 1), so a planted
# name cannot redirect the build or the binary copied out of it. Two builds of this crate on one computer at the same
# time must each set CARGO_TARGET_DIR. A relative CARGO_TARGET_DIR is read against the crate directory, as cargo does.
# A target directory that resolves inside the repository checkout or inside $HOME is refused and counted as a failed
# build (exit 1): rustc writes that path into the import-library symbol names, which --remap-path-prefix cannot
# rewrite, so the binary would carry this computer's paths (scripts/release/check_bundle_privacy.py rejects it). A
# target directory that resolves equal to or inside <out dir> is refused too (a TMPDIR that points inside <out dir>
# stays a refusal, not a fallback): everything in <out dir> is scanned and published as the release. The toolchain is
# checked before the target directory: a computer that cannot build is skipped even when its target directory would be
# refused.
#
# The build log is written inside the target directory, which has passed those checks: never as a loose name in
# TMPDIR, where another user could plant a symlink or a foreign file under it, and never in <out dir>. Its name
# carries the pid, it is created exclusively (a symlink or any other entry already at that name is refused, never
# written through or truncated), it is kept when the build fails and removed when it succeeds.
#
# Paths of this computer (the home directory, the checkout) are cut from the binary's panic locations
# (--remap-path-prefix), so it carries nothing private (scripts/release/check_bundle_privacy.py).
set -uo pipefail

main() {
  local out="${1:?usage: release.sh <out dir> [<os>/<arch> ...]}"
  shift
  local dir raw_out="$out"
  dir="$(cd "$(dirname "$0")" && pwd)" || {
    echo "persona-screen: FAILED (cannot resolve the script directory)"
    return 1
  }
  mkdir -p "$out" || {
    echo "persona-screen: FAILED (cannot create output directory $raw_out)"
    return 1
  }
  if ! out="$(cd "$out" && pwd)"; then
    echo "persona-screen: FAILED (cannot resolve output directory $raw_out)"
    return 1
  fi
  PATH="${HOME:+$HOME/.cargo/bin:}$PATH"
  local platforms=("$@")
  [ ${#platforms[@]} -gt 0 ] || platforms=(windows/amd64)
  local built=0 skipped=0 failed=0 p
  for p in "${platforms[@]}"; do
    build_one "$dir" "$out" "$p"
    case $? in
      0) built=$((built + 1)) ;;
      2) skipped=$((skipped + 1)) ;;
      *) failed=$((failed + 1)) ;;
    esac
  done
  local summary="SCREEN-RELEASE: $built built, $skipped skipped"
  [ "$failed" -gt 0 ] && summary+=", $failed failed"
  echo "$summary"
  [ "$failed" -eq 0 ]
}

# physical <absolute path>: the path with symlinks resolved, as `cd <path> && pwd -P`, for a path that need not
# exist yet: the deepest existing ancestor is resolved and the missing tail is appended, normalized. Without that
# normalization a tail such as missing/../target would reach the caller with a ".." inside it and read as outside
# every directory it is compared with.
physical() {
  local path="$1" rest="" base
  case "$path" in
    /*) ;;
    *) return 1 ;;
  esac
  while [ ! -d "$path" ]; do
    rest="${path##*/}${rest:+/$rest}"
    path="${path%/*}"
    [ -n "$path" ] || { path="/"; break; }
  done
  base="$(cd "$path" 2>/dev/null && pwd -P)" || return 1
  [ -n "$rest" ] || { echo "$base"; return 0; }
  normalize "${base%/}/$rest"
}

# normalize <absolute path>: resolve "." and ".." lexically. Every component it sees is either already resolved
# (the existing head) or does not exist (the missing tail), so no component is a symlink.
normalize() {
  local path="$1" out="" part
  while [ -n "$path" ]; do
    part="${path%%/*}"
    case "$part" in
      "" | .) ;;
      ..) out="${out%/*}" ;;
      *) out="$out/$part" ;;
    esac
    case "$path" in
      */*) path="${path#*/}" ;;
      *) path="" ;;
    esac
  done
  echo "${out:-/}"
}

# build_one <crate dir> <out dir> <os>/<arch>: 0 built, 2 skipped (this computer cannot), 1 failed.
build_one() {
  local dir="$1" out="$2" os="${3%/*}" arch="${3#*/}" target log repo out_dir sysroot want
  local target_dir requested resolved home private problem remap candidate artifact
  local -a wants
  if [ "$os" != windows ] || [ "$arch" != amd64 ]; then
    echo "note: persona-screen $os/$arch: no build (Windows amd64 only)"
    return 2
  fi
  # The toolchain comes first: a computer that cannot build skips, whatever its target directory is.
  if ! command -v cargo >/dev/null 2>&1; then
    echo "note: persona-screen $os/$arch: no Rust toolchain here (install rustup)"
    return 2
  fi
  if ! command -v rustc >/dev/null 2>&1; then
    echo "note: persona-screen $os/$arch: no Rust compiler here (install rustup)"
    return 2
  fi
  target=x86_64-pc-windows-gnu
  # The target is installed when its standard library is in the sysroot; that holds with or without rustup. The
  # target directory alone is not enough: an interrupted `rustup target add` leaves it without lib/.
  # Probed from the crate directory, where cargo runs: a toolchain pinned by the crate must select the same one for
  # the probe and for the build, whatever the caller's working directory is.
  sysroot="$(cd "$dir" && rustc --print sysroot 2>/dev/null)"
  if [ -z "$sysroot" ] || [ ! -d "$sysroot/lib/rustlib/$target/lib" ]; then
    echo "note: persona-screen $os/$arch: the Rust target $target isn't installed (rustup target add $target)"
    return 2
  fi
  if ! command -v x86_64-w64-mingw32-gcc >/dev/null 2>&1; then
    echo "note: persona-screen $os/$arch: needs the mingw-w64 linker x86_64-w64-mingw32-gcc"
    return 2
  fi
  if ! repo="$(cd "$dir/../.." && pwd -P)"; then
    echo "persona-screen $os/$arch: FAILED (cannot resolve the repository checkout from $dir)"
    return 1
  fi
  if ! out_dir="$(cd "$out" && pwd -P)"; then
    echo "persona-screen $os/$arch: FAILED (cannot resolve output directory $out)"
    return 1
  fi
  # One absolute, symlink-free build directory, used for both cargo and the copy below. Without CARGO_TARGET_DIR the
  # build goes to a neutral directory, never into the checkout: rustc writes the target directory's path into the
  # import-library symbol names and --remap-path-prefix does not rewrite those. The uid (the shell's EUID, no external
  # command) keeps the default name ours in a temp directory that other users can write to. That default follows
  # TMPDIR, so a TMPDIR that resolves inside $HOME or the checkout would make the script refuse its own default: it
  # then falls back to /tmp, and the fallback goes through the same checks as any other candidate.
  if [ -n "${CARGO_TARGET_DIR:-}" ]; then
    wants=("$CARGO_TARGET_DIR")
  else
    wants=("${TMPDIR:-/tmp}/persona-screen-target-$EUID" "/tmp/persona-screen-target-$EUID")
  fi
  home=""
  [ -z "${HOME:-}" ] || { home="$(physical "$HOME")" || home="${HOME%/}"; }
  private=""
  for want in "${wants[@]}"; do
    # cargo reads a relative CARGO_TARGET_DIR against the crate directory; make it absolute so the copy agrees.
    case "$want" in
      /*) ;;
      *) want="$dir/$want" ;;
    esac
    requested="$want"
    if ! resolved="$(physical "$want")"; then
      echo "persona-screen $os/$arch: FAILED (cannot resolve target directory $want)"
      return 1
    fi
    target_dir="$resolved"
    private=""
    case "$target_dir" in
      "$repo" | "$repo"/*) private="the repository checkout ($repo)" ;;
    esac
    if [ -z "$private" ] && [ -n "$home" ]; then
      case "$target_dir" in
        "$home" | "$home"/*) private="the home directory ($home)" ;;
      esac
    fi
    [ -z "$private" ] && break
  done
  if [ -n "$private" ]; then
    echo "persona-screen $os/$arch: FAILED: target directory $target_dir is inside $private; the binary would carry this computer's paths, so set CARGO_TARGET_DIR outside the checkout and outside your home directory"
    return 1
  fi
  # The build tree must stay out of <out dir>: everything there is scanned and published as the release.
  case "$target_dir" in
    "$out_dir" | "$out_dir"/*)
      echo "persona-screen $os/$arch: FAILED: target directory $target_dir is the output directory or inside it ($out_dir); the build tree would land in the release output, so set CARGO_TARGET_DIR outside <out dir>"
      return 1
      ;;
  esac
  # A target directory that already exists must be ours and a real directory. The default name sits in a temp
  # directory that other users can write to: a planted symlink would redirect the build and the binary copied out of
  # it, and another user's directory would swallow both. The same rule applies to a caller-provided CARGO_TARGET_DIR.
  # Both the path as asked for and its resolved form are checked.
  problem=""
  for candidate in "$requested" "$target_dir"; do
    if [ -L "$candidate" ]; then
      problem="$candidate is a symlink"
    elif [ -e "$candidate" ]; then
      if [ ! -d "$candidate" ]; then
        problem="$candidate is not a directory"
      elif [ ! -O "$candidate" ]; then
        problem="$candidate is not owned by the current user"
      fi
    fi
    [ -z "$problem" ] || break
  done
  if [ -n "$problem" ]; then
    echo "persona-screen $os/$arch: FAILED: unsafe target directory: $problem; the build must go to a real directory owned by the current user, so point CARGO_TARGET_DIR at one or clear that path"
    return 1
  fi
  # rustc keeps the last matching remap, so the checkout is remapped after (and wins over) the home directory. The
  # home path is remapped in both forms, as written and as resolved above, because tools record either one.
  remap="--remap-path-prefix=$repo=."
  if [ -n "$home" ]; then
    remap="--remap-path-prefix=$home=~ $remap"
    [ "${HOME%/}" = "$home" ] || remap="--remap-path-prefix=$HOME=~ $remap"
  fi
  # The build log lives inside the build directory, which was just checked: a real directory this user owns, outside
  # <out dir>, the checkout and $HOME. It is never a loose name in TMPDIR, where another user could plant a symlink
  # or a foreign file under it. It is created exclusively: a symlink or any other entry already at that name is
  # refused, never written through or truncated.
  mkdir -p "$target_dir" || {
    echo "persona-screen $os/$arch: FAILED (cannot create target directory $target_dir)"
    return 1
  }
  log="$target_dir/persona-screen-$os-$arch-$$.log"
  if [ -L "$log" ] || [ -e "$log" ] || ! (set -o noclobber; : >"$log") 2>/dev/null; then
    echo "persona-screen $os/$arch: FAILED: unsafe build log path: $log already exists (a planted symlink or file) or cannot be created; remove it and build again"
    return 1
  fi
  if ! (cd "$dir" && RUSTFLAGS="${RUSTFLAGS:-} $remap -C target-feature=+crt-static" \
      CARGO_TARGET_DIR="$target_dir" CARGO_TERM_QUIET=true \
      cargo build --locked --release --target "$target" >"$log" 2>&1); then
    echo "persona-screen $os/$arch: FAILED (see $log)"
    return 1
  fi
  rm -f "$log"
  artifact="$out/persona-screen-windows-amd64.exe"
  if ! cp "$target_dir/$target/release/persona-screen.exe" "$artifact"; then
    echo "persona-screen $os/$arch: FAILED (cannot copy the built binary to $artifact)"
    rm -f "$artifact"
    return 1
  fi
  if ! chmod 755 "$artifact"; then
    echo "persona-screen $os/$arch: FAILED (cannot chmod $artifact)"
    rm -f "$artifact"
    return 1
  fi
  echo "persona-screen $os/$arch: built"
  return 0
}

main "$@"
