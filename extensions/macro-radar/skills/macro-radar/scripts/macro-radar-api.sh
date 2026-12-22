#!/bin/bash
# macro-radar-api METHOD PATH [JSON_BODY]：调用「宏观经济日历」扩展的本地 Unix Socket 接口。
# 令牌经 stdin 传给 curl，不出现在命令行参数中；本脚本不打印令牌。
set -euo pipefail

usage() {
  cat >&2 <<'USAGE'
用法：
  macro-radar-api GET /summary | '/events?days=30&watch_only=1' | '/releases?days=7' | /recurring
  macro-radar-api POST /sync '{}'
  macro-radar-api POST /events '{...}'                    （带 id 为修改，否则新增）
  macro-radar-api POST /events/<id>/archive '{}'
  macro-radar-api POST /recurring '{...}'
USAGE
  exit 2
}

[ $# -ge 2 ] && [ $# -le 3 ] || usage
method=$1
path=$2
body=${3:-}

case "$path" in
  *..* | *[[:cntrl:]]* | *[[:space:]]*) usage ;;
esac
case "$method" in
  GET)
    [ -z "$body" ] || usage
    re='^/(summary|recurring|impact(\?[A-Za-z0-9_=&%.-]{1,120})?|events(\?[A-Za-z0-9_=&%.-]{1,240})?|releases(\?[A-Za-z0-9_=&%.-]{1,160})?)$'
    ;;
  POST)
    [ -n "$body" ] || usage
    re='^/(sync|events|events/[A-Za-z0-9:._-]{1,120}/archive|recurring)$'
    ;;
  *) usage ;;
esac
[[ $path =~ $re ]] || usage

if [ -z "${MACRO_RADAR_API_SOCKET:-}" ] || [ -z "${MACRO_RADAR_API_TOKEN:-}" ]; then
  echo "宏观经济日历扩展的本地接口当前不可用（扩展未运行，或 Persona 尚未注入连接通道）。" >&2
  exit 3
fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}/macro-radar-XXXXXX")
trap 'rm -rf "$tmp"' EXIT
data_args=()
if [ "$method" = POST ]; then
  printf '%s' "$body" >"$tmp/req"
  data_args=(-H 'Content-Type: application/json' --data-binary "@$tmp/req")
fi

code=$(
  printf 'header = "Authorization: Bearer %s"\n' "$MACRO_RADAR_API_TOKEN" |
    curl -sS -g --max-time 30 --unix-socket "$MACRO_RADAR_API_SOCKET" \
      -X "$method" -K - ${data_args[@]+"${data_args[@]}"} -o "$tmp/resp" -w '%{http_code}' "http://macro-radar$path"
) || { echo '{"ok":false,"error":"连不上宏观经济日历扩展的本地接口"}'; exit 1; }

cat "$tmp/resp"
echo
[ "${code%??}" = 2 ] || exit 1
