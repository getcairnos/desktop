#!/usr/bin/env bash
set -euo pipefail

# CairnOS Headless Linux CLI Compute Agent Installer
# 100% pure-white official installer: auto-detects arch, verifies SHA-256,
# provisions low-RAM swap fallback, optionally links EasyTier mesh (KCP, compression=none),
# initializes pairing, runs doctor check, and registers systemd service.
# Compatible with Bash 3.2+ (no associative arrays, no Bash 4+ case-modification expansions).

REPO="getcairnos/desktop"
# Official Tencent Cloud COS domestic static mirror & Cloudflare R2 global fallback mirror.
DEFAULT_COS_MIRROR="https://cairnos-1251061640.cos.ap-guangzhou.myqcloud.com/apps"
DEFAULT_R2_MIRROR="https://dl.cairnos.net/apps"
MIRROR=""
MIRROR_EXPLICIT="0"
VERSION="latest"
ROUTER=""
PAIR_CODE=""
TOKEN=""
NODE_NAME=""
BIND_IP=""
PORT="18620"
NO_SERVICE="0"
DRY_RUN="0"

MESH_NAME=""
MESH_SECRET=""
MESH_PEERS=()
EASYTIER_VERSION="latest"
EASYTIER_FALLBACK_VERSION="v2.6.4"
EASYTIER_REPO="EasyTier/EasyTier"
CURL_CONNECT_TIMEOUT="${CAIRN_CURL_CONNECT_TIMEOUT:-10}"
CURL_MAX_TIME="${CAIRN_CURL_MAX_TIME:-60}"
CURL_PROBE_MAX_TIME="${CAIRN_CURL_PROBE_MAX_TIME:-10}"

TMP_DIR=""

# Testable system path / behavior overrides (defaults are standard Linux paths).
CAIRN_PROC_MEMINFO="${CAIRN_PROC_MEMINFO:-/proc/meminfo}"
CAIRN_PROC_SWAPS="${CAIRN_PROC_SWAPS:-/proc/swaps}"
CAIRN_FSTAB_PATH="${CAIRN_FSTAB_PATH:-/etc/fstab}"
CAIRN_SWAPFILE_PATH="${CAIRN_SWAPFILE_PATH:-/swapfile-cairn}"
CAIRN_MESH_WAIT_SEC="${CAIRN_MESH_WAIT_SEC:-20}"
CAIRN_OPT_EASYTIER_DIR="${CAIRN_OPT_EASYTIER_DIR:-/opt/easytier}"
CAIRN_EASYTIER_CLI_BIN="${CAIRN_EASYTIER_CLI_BIN:-}"

usage() {
  cat <<'EOF'
用法:
  curl -fsSL https://raw.githubusercontent.com/getcairnos/desktop/main/scripts/install-compute-agent.sh | bash -s -- \
    --router http://10.126.126.1 --pair-code ABCD-EFGH

可选参数:
  --router <URL>             成蹊路由器地址（必填，例如 http://10.126.126.1）
  --pair-code <CODE>         路由器配对码（与 --token 二选一）
  --token <TOKEN>            已有 HostToken（与 --pair-code 二选一）
  --node-name <NAME>         节点名称（默认主机名）
  --bind <IP>                网关私网/组网监听 IP（严禁 0.0.0.0 或公网 IP）
  --port <PORT>              本地 OpenAI 网关端口（默认 18620）
  --mesh-name <NAME>         EasyTier 异地组网网络名（与 --mesh-secret 同时传入时自动联动）
  --mesh-secret <SECRET>     EasyTier 异地组网密钥（仅写入 0600 权限 env 文件，严禁打印明文）
  --mesh-peers <PEERS>       EasyTier 对端节点地址（支持逗号分隔或多次传入，如 tcp://a:11010,udp://b:11010）
  --easytier-version <TAG>   指定 EasyTier 版本标签（默认 latest）
  --mirror <URL>             Release 下载镜像前缀（优先使用该镜像；传 off/none 禁用默认国内备源，亦可用环境变量 CAIRN_COMPUTE_MIRROR_URL 覆盖默认备源）
  --version <TAG>            指定 cairn-compute-agent 版本标签（默认 latest）
  --no-service               仅安装并初始化，不自动注册 systemd 服务
  --dry-run                  演练模式：校验参数并打印计划操作（自动脱敏），不修改系统
EOF
}

require_arg() {
  if [[ $# -lt 2 || -z "${2:-}" ]]; then
    echo "[ERROR] 参数 $1 缺少值" >&2
    exit 1
  fi
}

redact_secret() {
  local raw="${1:-}"
  if [[ -z "$raw" ]]; then
    printf '%s' "(未配置)"
    return 0
  fi
  printf '%s' "****"
}

validate_no_newlines() {
  local label="$1"
  local val="$2"
  case "$val" in
    *$'\n'*|*$'\r'*)
      echo "[ERROR] 参数 ${label} 包含非法换行符" >&2
      exit 1
      ;;
  esac
}

append_mesh_peers() {
  local raw="$1"
  local had_noglob="0"
  case "$-" in
    *f*) had_noglob="1" ;;
  esac
  set -f
  local IFS=','
  local item=""
  for item in $raw; do
    # Trim leading/trailing spaces (Bash 3.2 compatible)
    item="$(printf '%s' "$item" | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')"
    if [[ -z "$item" ]]; then
      continue
    fi
    validate_no_newlines "--mesh-peers" "$item"
    # Explicitly reject quotes, backslashes, percent signs (systemd specifiers), whitespace, and control chars
    case "$item" in
      *\"*|*\\*|*%*|*[[:space:]]*|*[[:cntrl:]]*)
        if [[ "$had_noglob" != "1" ]]; then set +f; fi
        echo "[ERROR] --mesh-peers 包含非法字符: ${item}" >&2
        exit 1
        ;;
    esac
    if ! printf '%s\n' "$item" | grep -Eq '^(tcp|udp|wg|ws|wss|quic)://(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9._-]+)(:[0-9]{1,5})?(/[A-Za-z0-9._~:/?#@!$&()*+,;=-]*)?$'; then
      if [[ "$had_noglob" != "1" ]]; then set +f; fi
      echo "[ERROR] 无效的 --mesh-peers 地址格式: ${item}" >&2
      exit 1
    fi
    MESH_PEERS+=("$item")
  done
  if [[ "$had_noglob" != "1" ]]; then
    set +f
  fi
}

current_uid() {
  if [[ -n "${CAIRN_TEST_EUID:-}" ]]; then
    printf '%s' "$CAIRN_TEST_EUID"
    return 0
  fi
  id -u
}

parse_mem_total_kb() {
  local meminfo_file="${1:-$CAIRN_PROC_MEMINFO}"
  if [[ ! -r "$meminfo_file" ]]; then
    printf '%s' "0"
    return 0
  fi
  awk '/^MemTotal:/ { print $2; exit }' "$meminfo_file" 2>/dev/null || printf '%s' "0"
}

has_active_swap() {
  local swaps_file="${1:-$CAIRN_PROC_SWAPS}"
  if [[ -r "$swaps_file" ]]; then
    local lines
    lines="$(awk 'NF > 0 { c++ } END { print c+0 }' "$swaps_file" 2>/dev/null || printf '0')"
    if [[ "$lines" -gt 1 ]]; then
      return 0
    fi
  fi
  if [[ "$swaps_file" == "/proc/swaps" ]] && command -v swapon >/dev/null 2>&1; then
    local active
    active="$(swapon --show --noheadings 2>/dev/null || true)"
    if [[ -n "$active" ]]; then
      return 0
    fi
  fi
  return 1
}

should_create_swap() {
  local os_name="$1"
  local uid_val="$2"
  local meminfo_file="${3:-$CAIRN_PROC_MEMINFO}"
  local swaps_file="${4:-$CAIRN_PROC_SWAPS}"

  if [[ "$os_name" != "linux" ]]; then
    return 1
  fi
  if [[ "$uid_val" -ne 0 ]]; then
    return 1
  fi
  local mem_kb
  mem_kb="$(parse_mem_total_kb "$meminfo_file")"
  case "$mem_kb" in
    ''|*[!0-9]*) return 1 ;;
  esac
  if [[ "$mem_kb" -le 0 || "$mem_kb" -gt 2097152 ]]; then
    return 1
  fi
  if has_active_swap "$swaps_file"; then
    return 1
  fi
  return 0
}

ensure_low_mem_swap() {
  local os_name="$1"
  local uid_val
  uid_val="$(current_uid)"

  if ! should_create_swap "$os_name" "$uid_val" "$CAIRN_PROC_MEMINFO" "$CAIRN_PROC_SWAPS"; then
    return 0
  fi

  local mem_kb
  mem_kb="$(parse_mem_total_kb "$CAIRN_PROC_MEMINFO")"
  local mem_mb=$(( mem_kb / 1024 ))
  echo "[SWAP] 检测到低内存主机 (${mem_mb} MiB <= 2048 MiB) 且无活跃 Swap，准备配置 2 GiB 防 OOM Swap (${CAIRN_SWAPFILE_PATH})..."

  if [[ "$DRY_RUN" == "1" ]]; then
    echo "  -> [DRY-RUN] 将以 0600 权限创建 ${CAIRN_SWAPFILE_PATH} (2 GiB)，执行 mkswap/swapon 并幂等写入 ${CAIRN_FSTAB_PATH}"
    return 0
  fi

  local swap_ok="0"
  if [[ ! -f "$CAIRN_SWAPFILE_PATH" ]]; then
    if ( umask 077 && fallocate -l 2G "$CAIRN_SWAPFILE_PATH" 2>/dev/null && chmod 0600 "$CAIRN_SWAPFILE_PATH" && mkswap "$CAIRN_SWAPFILE_PATH" >/dev/null 2>&1 && swapon "$CAIRN_SWAPFILE_PATH" 2>/dev/null ); then
      swap_ok="1"
    else
      rm -f "$CAIRN_SWAPFILE_PATH"
      echo "  -> fallocate/swapon 未就绪，自动清理并回退 dd 重试创建 2 GiB Swap 文件..."
      if ( umask 077 && dd if=/dev/zero of="$CAIRN_SWAPFILE_PATH" bs=1M count=2048 >/dev/null 2>&1 && chmod 0600 "$CAIRN_SWAPFILE_PATH" && mkswap "$CAIRN_SWAPFILE_PATH" >/dev/null 2>&1 && swapon "$CAIRN_SWAPFILE_PATH" 2>/dev/null ); then
        swap_ok="1"
      else
        rm -f "$CAIRN_SWAPFILE_PATH"
      fi
    fi
  else
    chmod 0600 "$CAIRN_SWAPFILE_PATH" 2>/dev/null || true
    if swapon "$CAIRN_SWAPFILE_PATH" 2>/dev/null || ( mkswap "$CAIRN_SWAPFILE_PATH" >/dev/null 2>&1 && swapon "$CAIRN_SWAPFILE_PATH" 2>/dev/null ); then
      swap_ok="1"
    fi
  fi

  if [[ "$swap_ok" != "1" ]]; then
    echo "[WARN] 无法启用 Swap（可能处于缺少 CAP_SYS_ADMIN 的容器环境或受限文件系统），已清理临时文件并降级继续安装" >&2
    return 0
  fi

  if [[ -f "$CAIRN_FSTAB_PATH" ]]; then
    if ! awk -v p="$CAIRN_SWAPFILE_PATH" '$1 == p { found=1; exit } END { exit !found }' "$CAIRN_FSTAB_PATH"; then
      printf '%s none swap sw 0 0\n' "$CAIRN_SWAPFILE_PATH" >> "$CAIRN_FSTAB_PATH"
    fi
  else
    printf '%s none swap sw 0 0\n' "$CAIRN_SWAPFILE_PATH" > "$CAIRN_FSTAB_PATH"
  fi
  echo "  -> [OK] 2 GiB Swap 已启用并持久化写入 ${CAIRN_FSTAB_PATH}"
}

map_easytier_arch() {
  local raw="$1"
  case "$raw" in
    x86_64|amd64)   printf '%s' "x86_64" ;;
    aarch64|arm64)  printf '%s' "aarch64" ;;
    *)
      echo "[ERROR] EasyTier 不支持的 CPU 架构: $raw（仅支持 x86_64 / aarch64）" >&2
      return 1
      ;;
  esac
}

render_easytier_service() {
  local bin_path="$1"
  local env_file="$2"
  local is_system="$3"
  shift 3

  local wanted_by="default.target"
  if [[ "$is_system" == "1" ]]; then
    wanted_by="multi-user.target"
  fi

  local exec_cmd="\"${bin_path}\" --dhcp --no-listener --rpc-portal 127.0.0.1:15888 --rpc-portal-whitelist 127.0.0.1,::1 --enable-kcp-proxy --compression none"
  local peer=""
  for peer in "$@"; do
    exec_cmd="${exec_cmd} --peers \"${peer}\""
  done

  cat <<EOF
[Unit]
Description=CairnOS EasyTier Mesh Networking Service
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
EnvironmentFile=${env_file}
ExecStart=${exec_cmd}
Restart=always
RestartSec=3
LimitNOFILE=65536
NoNewPrivileges=true

[Install]
WantedBy=${wanted_by}
EOF
}

escape_systemd_env_val() {
  printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
}

write_easytier_env_file() {
  local env_file="$1"
  local mesh_name="$2"
  local mesh_secret="$3"
  local env_dir
  env_dir="$(dirname "$env_file")"

  local esc_name
  local esc_secret
  esc_name="$(escape_systemd_env_val "$mesh_name")"
  esc_secret="$(escape_systemd_env_val "$mesh_secret")"

  mkdir -p "$env_dir"
  chmod 0700 "$env_dir" 2>/dev/null || true
  (
    umask 077
    printf 'ET_NETWORK_NAME="%s"\nET_NETWORK_SECRET="%s"\n' "$esc_name" "$esc_secret" > "$env_file"
  )
  chmod 0600 "$env_file"
}

is_valid_binary_file() {
  local f="$1"
  if [[ ! -s "$f" ]]; then
    return 1
  fi
  # Reject HTML error pages mistakenly downloaded as binaries
  if head -c 64 "$f" 2>/dev/null | grep -Eiq '<!doctype|<html'; then
    return 1
  fi
  return 0
}

is_valid_zip_file() {
  local f="$1"
  if ! is_valid_binary_file "$f"; then
    return 1
  fi
  # Check ZIP magic header ("PK" = 0x50 0x4b) using POSIX/BusyBox-safe head + od (avoid GNU-only od -N2)
  if command -v od >/dev/null 2>&1; then
    local magic=""
    magic="$(head -c 2 "$f" 2>/dev/null | od -An -tx1 2>/dev/null | tr -d ' \t\r\n' || true)"
    if [[ "$magic" != "504b" ]]; then
      return 1
    fi
  fi
  if command -v unzip >/dev/null 2>&1; then
    unzip -tqq "$f" >/dev/null 2>&1 || return 1
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as zf:
    sys.exit(0 if zf.testzip() is None else 1)' "$f" >/dev/null 2>&1 || return 1
  fi
  return 0
}

link_or_copy_existing_bin() {
  local src_path="$1"
  local dst_path="$2"
  if [[ ! -f "$src_path" || ! -x "$src_path" ]]; then
    return 1
  fi
  if [[ -f "$dst_path" && -x "$dst_path" ]]; then
    return 0
  fi
  if [[ "$src_path" == "$dst_path" || "$src_path" -ef "$dst_path" ]]; then
    return 0
  fi
  # Resolve relative src_path to absolute before symlinking to prevent self-referential/broken links
  local abs_src="$src_path"
  case "$abs_src" in
    /*) ;;
    *)
      local src_dir
      src_dir="$(cd "$(dirname "$abs_src")" 2>/dev/null && pwd || true)"
      if [[ -n "$src_dir" ]]; then
        abs_src="${src_dir}/$(basename "$abs_src")"
      else
        abs_src=""
      fi
      ;;
  esac
  local dst_dir
  dst_dir="$(dirname "$dst_path")"
  mkdir -p "$dst_dir"
  if [[ -n "$abs_src" ]] && ln -sf "$abs_src" "$dst_path" 2>/dev/null && [[ -f "$dst_path" && -x "$dst_path" ]]; then
    return 0
  fi
  install -m 0755 "$src_path" "$dst_path"
  [[ -f "$dst_path" && -x "$dst_path" ]]
}

is_mirror_disabled_token() {
  local lower
  lower="$(printf '%s' "${1:-}" | tr '[:upper:]' '[:lower:]')"
  [[ "$lower" == "off" || "$lower" == "none" ]]
}

# Resolve domestic fallback mirror URL (used when primary GitHub download fails).
# Priority: --mirror off/none disables fallback; otherwise CAIRN_COMPUTE_MIRROR_URL overrides
# DEFAULT_COS_MIRROR (and "off"/"none" disables fallback).
resolve_fallback_mirror() {
  if [[ "$MIRROR_EXPLICIT" == "1" ]]; then
    if is_mirror_disabled_token "$MIRROR"; then
      printf '%s' ""
      return 0
    fi
    # Explicit --mirror URL replaces the primary source directly; no separate fallback needed.
    printf '%s' ""
    return 0
  fi
  if [[ -n "${CAIRN_COMPUTE_MIRROR_URL+x}" ]]; then
    local env_val="${CAIRN_COMPUTE_MIRROR_URL}"
    if is_mirror_disabled_token "$env_val"; then
      printf '%s' ""
      return 0
    fi
    if [[ -n "$env_val" ]]; then
      printf '%s' "${env_val%/}"
      return 0
    fi
  fi
  printf '%s' "${DEFAULT_COS_MIRROR%/}"
}

resolve_r2_fallback_mirror() {
  if [[ "$MIRROR_EXPLICIT" == "1" ]]; then
    printf '%s' ""
    return 0
  fi
  if [[ -n "${CAIRN_COMPUTE_MIRROR_URL+x}" ]] && is_mirror_disabled_token "${CAIRN_COMPUTE_MIRROR_URL}"; then
    printf '%s' ""
    return 0
  fi
  if [[ -n "${CAIRN_COMPUTE_R2_MIRROR_URL+x}" ]]; then
    local env_val="${CAIRN_COMPUTE_R2_MIRROR_URL}"
    if is_mirror_disabled_token "$env_val"; then
      printf '%s' ""
      return 0
    fi
    if [[ -n "$env_val" ]]; then
      printf '%s' "${env_val%/}"
      return 0
    fi
  fi
  printf '%s' "${DEFAULT_R2_MIRROR%/}"
}

resolve_explicit_mirror() {
  if [[ "$MIRROR_EXPLICIT" == "1" ]] && [[ -n "$MIRROR" ]] && ! is_mirror_disabled_token "$MIRROR"; then
    printf '%s' "${MIRROR%/}"
    return 0
  fi
  printf '%s' ""
}

try_install_unzip() {
  local uid_val
  uid_val="$(current_uid)"
  if [[ "$uid_val" -ne 0 ]]; then
    return 1
  fi
  if command -v apt-get >/dev/null 2>&1; then
    echo "  -> 未检测到 unzip，尝试通过 apt-get 自动补装..."
    DEBIAN_FRONTEND=noninteractive apt-get update -qq </dev/null >/dev/null 2>&1 || true
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq unzip </dev/null >/dev/null 2>&1 || true
  elif command -v dnf >/dev/null 2>&1; then
    echo "  -> 未检测到 unzip，尝试通过 dnf 自动补装..."
    dnf install -y -q unzip </dev/null >/dev/null 2>&1 || true
  elif command -v yum >/dev/null 2>&1; then
    echo "  -> 未检测到 unzip，尝试通过 yum 自动补装..."
    yum install -y -q unzip </dev/null >/dev/null 2>&1 || true
  elif command -v apk >/dev/null 2>&1; then
    echo "  -> 未检测到 unzip，尝试通过 apk 自动补装..."
    apk add --no-cache -q unzip </dev/null >/dev/null 2>&1 || true
  elif command -v pacman >/dev/null 2>&1; then
    echo "  -> 未检测到 unzip，尝试通过 pacman 自动补装..."
    pacman -Sy --noconfirm --needed unzip </dev/null >/dev/null 2>&1 || true
  elif command -v zypper >/dev/null 2>&1; then
    echo "  -> 未检测到 unzip，尝试通过 zypper 自动补装..."
    zypper --non-interactive install -y unzip </dev/null >/dev/null 2>&1 || true
  fi
  command -v unzip >/dev/null 2>&1
}

extract_zip_archive() {
  local archive_path="$1"
  local dest_dir="$2"

  mkdir -p "$dest_dir"
  if command -v unzip >/dev/null 2>&1; then
    unzip -oq "$archive_path" -d "$dest_dir"
    return $?
  fi

  if try_install_unzip; then
    unzip -oq "$archive_path" -d "$dest_dir"
    return $?
  fi

  if command -v python3 >/dev/null 2>&1; then
    echo "  -> 系统缺少 unzip，自动回退 python3 -m zipfile 解压..."
    python3 -m zipfile -e "$archive_path" "$dest_dir"
    return $?
  fi

  echo "[ERROR] 下载了 zip 压缩包但系统缺少 unzip 且 python3 不可用，请先安装 unzip 或提供直下二进制镜像" >&2
  return 1
}

download_easytier_from_urls() {
  local tmp_dir="$1"
  shift
  local u=""
  for u in "$@"; do
    local candidate="${tmp_dir}/easytier-download"
    rm -f "$candidate"
    if curl -fsSL --connect-timeout "${CURL_CONNECT_TIMEOUT}" --max-time "${CURL_MAX_TIME}" "$u" -o "$candidate" 2>/dev/null; then
      case "$u" in
        *.zip)
          if is_valid_zip_file "$candidate"; then
            EASYTIER_DOWNLOADED_PATH="$candidate"
            EASYTIER_DOWNLOADED_IS_ZIP="1"
            EASYTIER_DOWNLOADED_URL="$u"
            return 0
          fi
          ;;
        *)
          if is_valid_binary_file "$candidate"; then
            EASYTIER_DOWNLOADED_PATH="$candidate"
            EASYTIER_DOWNLOADED_IS_ZIP="0"
            EASYTIER_DOWNLOADED_URL="$u"
            return 0
          fi
          ;;
      esac
    fi
  done
  return 1
}

install_easytier_binary() {
  local et_arch="$1"
  local target_bin="$2"
  local tmp_dir="$3"
  local target_dir
  target_dir="$(dirname "$target_bin")"
  local target_cli="${target_dir}/easytier-cli"
  local opt_core="${CAIRN_OPT_EASYTIER_DIR}/easytier-core"
  local opt_cli="${CAIRN_OPT_EASYTIER_DIR}/easytier-cli"

  if [[ -f "$target_bin" && -x "$target_bin" ]]; then
    if [[ ! ( -f "$target_cli" && -x "$target_cli" ) && -f "$opt_cli" && -x "$opt_cli" ]]; then
      link_or_copy_existing_bin "$opt_cli" "$target_cli" || true
    fi
    echo "  -> 已存在可执行文件 ${target_bin}，跳过重复下载"
    return 0
  fi

  # Prefer reusing pre-installed /opt/easytier/easytier-core (and easytier-cli) before downloading
  if [[ -f "$opt_core" && -x "$opt_core" ]]; then
    if link_or_copy_existing_bin "$opt_core" "$target_bin"; then
      if [[ -f "$opt_cli" && -x "$opt_cli" && ! ( -f "$target_cli" && -x "$target_cli" ) ]]; then
        link_or_copy_existing_bin "$opt_cli" "$target_cli" || true
      fi
      echo "  -> 检测到本机已安装 ${opt_core}，直接复用至 ${target_bin}（跳过重复下载）"
      return 0
    fi
  fi

  # Next check if easytier-core is already available on PATH
  local path_core=""
  path_core="$(command -v easytier-core 2>/dev/null || true)"
  if [[ -n "$path_core" && -f "$path_core" && -x "$path_core" ]]; then
    if link_or_copy_existing_bin "$path_core" "$target_bin"; then
      local path_cli
      path_cli="$(dirname "$path_core")/easytier-cli"
      if [[ -f "$path_cli" && -x "$path_cli" && ! ( -f "$target_cli" && -x "$target_cli" ) ]]; then
        link_or_copy_existing_bin "$path_cli" "$target_cli" || true
      fi
      echo "  -> 检测到 PATH 已存在 ${path_core}，直接复用至 ${target_bin}（跳过重复下载）"
      return 0
    fi
  fi

  local explicit_mirror
  explicit_mirror="$(resolve_explicit_mirror)"
  local fallback_mirror
  fallback_mirror="$(resolve_fallback_mirror)"
  local r2_fallback_mirror
  r2_fallback_mirror="$(resolve_r2_fallback_mirror)"

  EASYTIER_DOWNLOADED_PATH=""
  EASYTIER_DOWNLOADED_IS_ZIP="0"
  EASYTIER_DOWNLOADED_URL=""

  if [[ -n "$explicit_mirror" ]]; then
    local explicit_urls=()
    if [[ "$EASYTIER_VERSION" != "latest" ]]; then
      explicit_urls+=("${explicit_mirror}/easytier-linux-${et_arch}-${EASYTIER_VERSION}.zip")
    fi
    explicit_urls+=("${explicit_mirror}/easytier-linux-${et_arch}-${EASYTIER_FALLBACK_VERSION}.zip")
    explicit_urls+=("${explicit_mirror}/easytier-linux-${et_arch}.zip")
    explicit_urls+=("${explicit_mirror}/easytier-core-linux-${et_arch}")
    download_easytier_from_urls "$tmp_dir" "${explicit_urls[@]}" || true
  else
    # 1. Prefer domestic COS mirror, then global Cloudflare R2 fallback mirror
    if [[ -n "$fallback_mirror" ]]; then
      local cos_urls=()
      if [[ "$EASYTIER_VERSION" != "latest" && "$EASYTIER_VERSION" != "$EASYTIER_FALLBACK_VERSION" ]]; then
        cos_urls+=("${fallback_mirror}/easytier-linux-${et_arch}-${EASYTIER_VERSION}.zip")
      fi
      cos_urls+=("${fallback_mirror}/easytier-linux-${et_arch}-${EASYTIER_FALLBACK_VERSION}.zip")
      cos_urls+=("${fallback_mirror}/easytier-linux-${et_arch}.zip")
      cos_urls+=("${fallback_mirror}/easytier-core-linux-${et_arch}")
      if download_easytier_from_urls "$tmp_dir" "${cos_urls[@]}"; then
        echo "  -> 已从国内备源下载 EasyTier: ${EASYTIER_DOWNLOADED_URL}"
      fi
    fi

    if [[ -z "$EASYTIER_DOWNLOADED_PATH" && -n "$r2_fallback_mirror" && "$r2_fallback_mirror" != "$fallback_mirror" ]]; then
      local r2_urls=()
      if [[ "$EASYTIER_VERSION" != "latest" && "$EASYTIER_VERSION" != "$EASYTIER_FALLBACK_VERSION" ]]; then
        r2_urls+=("${r2_fallback_mirror}/easytier-linux-${et_arch}-${EASYTIER_VERSION}.zip")
      fi
      r2_urls+=("${r2_fallback_mirror}/easytier-linux-${et_arch}-${EASYTIER_FALLBACK_VERSION}.zip")
      r2_urls+=("${r2_fallback_mirror}/easytier-linux-${et_arch}.zip")
      r2_urls+=("${r2_fallback_mirror}/easytier-core-linux-${et_arch}")
      if download_easytier_from_urls "$tmp_dir" "${r2_urls[@]}"; then
        echo "  -> 已从 Cloudflare R2 全球备源下载 EasyTier: ${EASYTIER_DOWNLOADED_URL}"
      fi
    fi

    # 2. Fallback to GitHub direct release URLs (official COS & R2 mirrors are already tried first above)
    if [[ -z "$EASYTIER_DOWNLOADED_PATH" ]]; then
      local gh_urls=()
      if [[ "$EASYTIER_VERSION" == "latest" ]]; then
        local resolved_tag=""
        resolved_tag="$(curl -fsSLI --connect-timeout "${CURL_CONNECT_TIMEOUT}" --max-time "${CURL_PROBE_MAX_TIME}" "https://github.com/${EASYTIER_REPO}/releases/latest" 2>/dev/null \
          | awk 'tolower($1)=="location:" { loc=$2 } END { print loc }' | tr -d '\r\n' | sed 's#.*/tag/##' || true)"
        if [[ -n "$resolved_tag" ]] && printf '%s\n' "$resolved_tag" | grep -Eq '^v?[0-9A-Za-z._-]+$'; then
          gh_urls+=("https://github.com/${EASYTIER_REPO}/releases/download/${resolved_tag}/easytier-linux-${et_arch}-${resolved_tag}.zip")
        fi
        gh_urls+=("https://github.com/${EASYTIER_REPO}/releases/download/${EASYTIER_FALLBACK_VERSION}/easytier-linux-${et_arch}-${EASYTIER_FALLBACK_VERSION}.zip")
        gh_urls+=("https://github.com/${EASYTIER_REPO}/releases/latest/download/easytier-linux-${et_arch}.zip")
        gh_urls+=("https://github.com/${EASYTIER_REPO}/releases/latest/download/easytier-core-linux-${et_arch}")
      else
        gh_urls+=("https://github.com/${EASYTIER_REPO}/releases/download/${EASYTIER_VERSION}/easytier-linux-${et_arch}-${EASYTIER_VERSION}.zip")
        gh_urls+=("https://github.com/${EASYTIER_REPO}/releases/download/${EASYTIER_VERSION}/easytier-linux-${et_arch}.zip")
        gh_urls+=("https://github.com/${EASYTIER_REPO}/releases/download/${EASYTIER_VERSION}/easytier-core-linux-${et_arch}")
      fi

      if download_easytier_from_urls "$tmp_dir" "${gh_urls[@]}"; then
        echo "  -> 已下载 EasyTier: ${EASYTIER_DOWNLOADED_URL}"
      fi
    fi
  fi

  local downloaded="$EASYTIER_DOWNLOADED_PATH"
  local dl_is_zip="$EASYTIER_DOWNLOADED_IS_ZIP"

  if [[ -z "$downloaded" ]]; then
    echo "[ERROR] 下载 easytier-core 失败（架构 ${et_arch}），请检查网络或指定 --mirror" >&2
    return 1
  fi

  local extracted_bin=""
  local extracted_cli=""
  if [[ "$dl_is_zip" == "1" ]]; then
    local unzip_dir="${tmp_dir}/easytier-unzip"
    extract_zip_archive "$downloaded" "$unzip_dir"
    extracted_bin="$(find "$unzip_dir" -type f -name 'easytier-core' | head -n 1 || true)"
    extracted_cli="$(find "$unzip_dir" -type f -name 'easytier-cli' | head -n 1 || true)"
  else
    extracted_bin="$downloaded"
  fi

  if [[ -z "$extracted_bin" ]] || ! is_valid_binary_file "$extracted_bin"; then
    echo "[ERROR] easytier-core 文件为空或格式非法" >&2
    return 1
  fi

  install -m 0755 "$extracted_bin" "$target_bin"
  if [[ ! ( -f "$target_bin" && -x "$target_bin" ) ]]; then
    echo "[ERROR] easytier-core 安装后不可执行: ${target_bin}" >&2
    return 1
  fi
  if [[ -n "$extracted_cli" && ! ( -f "$target_cli" && -x "$target_cli" ) ]] && is_valid_binary_file "$extracted_cli"; then
    install -m 0755 "$extracted_cli" "$target_cli" 2>/dev/null || true
  fi
  echo "  -> easytier-core 已安装至 ${target_bin}"
}

download_compute_agent_and_sums() {
  local bin_name="$1"
  local tmp_dir="$2"
  local primary_base="$3"
  local fallback_base="$4"
  local r2_fallback_base="${5:-}"

  local sources=("$primary_base")
  if [[ -n "$fallback_base" && "$fallback_base" != "$primary_base" ]]; then
    sources+=("$fallback_base")
  fi
  if [[ -n "$r2_fallback_base" && "$r2_fallback_base" != "$primary_base" && "$r2_fallback_base" != "$fallback_base" ]]; then
    sources+=("$r2_fallback_base")
  fi

  local idx=0
  local src=""
  for src in "${sources[@]}"; do
    if [[ "$idx" -gt 0 ]]; then
      echo "  -> 主源下载失败，自动回退备源 (${src})..."
    fi
    rm -f "${tmp_dir}/${bin_name}" "${tmp_dir}/SHA256SUMS.txt"
    if curl -fsSL --connect-timeout "${CURL_CONNECT_TIMEOUT}" --max-time "${CURL_MAX_TIME}" "${src}/${bin_name}" -o "${tmp_dir}/${bin_name}" \
      && curl -fsSL --connect-timeout "${CURL_CONNECT_TIMEOUT}" --max-time "${CURL_MAX_TIME}" "${src}/SHA256SUMS.txt" -o "${tmp_dir}/SHA256SUMS.txt" \
      && is_valid_binary_file "${tmp_dir}/${bin_name}" \
      && [[ -s "${tmp_dir}/SHA256SUMS.txt" ]]; then
      return 0
    fi
    idx=$(( idx + 1 ))
  done

  rm -f "${tmp_dir}/${bin_name}" "${tmp_dir}/SHA256SUMS.txt"
  echo "[ERROR] 下载 ${bin_name} 与 SHA256SUMS.txt 失败（已尝试全部可用下载源）" >&2
  return 1
}

detect_mesh_ip_from_lines() {
  # Parse lines of `ip -4 -o addr show` format:
  #   4: tun0    inet 10.126.126.2/24 scope global tun0
  awk '
    {
      iface = $2
      ip = ""
      for (i = 1; i <= NF; i++) {
        if ($i == "inet" && (i + 1) <= NF) {
          ip = $(i + 1)
          sub(/\/.*/, "", ip)
          break
        }
      }
      if (ip == "") next
      split(ip, oct, ".")
      is_mesh_ip = (oct[1] == 10) || (oct[1] == 100 && oct[2] >= 64 && oct[2] <= 127)
      is_mesh_if = (iface ~ /^(tun|utun|easytier|et)/)
      if (is_mesh_if && is_mesh_ip) {
        print iface " " ip
        exit
      }
    }
  '
}

wait_for_mesh_ip() {
  local max_sec="${1:-$CAIRN_MESH_WAIT_SEC}"
  local elapsed=0
  while [[ "$elapsed" -lt "$max_sec" ]]; do
    local found=""
    if command -v ip >/dev/null 2>&1; then
      found="$(ip -4 -o addr show 2>/dev/null | detect_mesh_ip_from_lines || true)"
    fi
    if [[ -n "$found" ]]; then
      echo "  -> [OK] 异地组网虚拟网卡已就绪: ${found}"
      return 0
    fi
    sleep 1
    elapsed=$(( elapsed + 1 ))
  done
  echo "[WARN] 等待 ${max_sec}s 仍未检测到异地组网私网 IP (10.x / 100.64.x)，将继续初始化（请稍后检查 cairn-easytier 服务状态）" >&2
  return 0
}

find_easytier_cli() {
  local install_dir="${1:-}"
  if [[ -n "${CAIRN_EASYTIER_CLI_BIN:-}" && -f "${CAIRN_EASYTIER_CLI_BIN}" && -x "${CAIRN_EASYTIER_CLI_BIN}" ]]; then
    printf '%s' "${CAIRN_EASYTIER_CLI_BIN}"
    return 0
  fi
  if [[ -n "$install_dir" && -f "${install_dir}/easytier-cli" && -x "${install_dir}/easytier-cli" ]]; then
    printf '%s' "${install_dir}/easytier-cli"
    return 0
  fi
  local from_path=""
  from_path="$(command -v easytier-cli 2>/dev/null || true)"
  if [[ -n "$from_path" && -f "$from_path" && -x "$from_path" ]]; then
    printf '%s' "$from_path"
    return 0
  fi
  if [[ -f "${CAIRN_OPT_EASYTIER_DIR}/easytier-cli" && -x "${CAIRN_OPT_EASYTIER_DIR}/easytier-cli" ]]; then
    printf '%s' "${CAIRN_OPT_EASYTIER_DIR}/easytier-cli"
    return 0
  fi
  return 1
}

extract_url_scheme() {
  case "$1" in
    https://*) printf '%s' "https" ;;
    http://*)  printf '%s' "http" ;;
    *)         printf '%s' "" ;;
  esac
}

extract_url_host() {
  local url="$1"
  local rest="${url#http://}"
  if [[ "$rest" == "$url" ]]; then
    rest="${url#https://}"
  fi
  rest="${rest%%/*}"
  rest="${rest%%:*}"
  printf '%s' "$rest"
}

extract_url_port() {
  local url="$1"
  local rest="${url#http://}"
  if [[ "$rest" == "$url" ]]; then
    rest="${url#https://}"
  fi
  local hostport="${rest%%/*}"
  case "$hostport" in
    *:*)
      local p="${hostport##*:}"
      if printf '%s\n' "$p" | grep -Eq '^[0-9]{1,5}$'; then
        printf '%s' "$p"
        return 0
      fi
      ;;
  esac
  printf '%s' ""
}

is_valid_cairnos_session_body() {
  local body_file="$1"
  if [[ ! -s "$body_file" ]]; then
    return 1
  fi
  if head -c 128 "$body_file" 2>/dev/null | grep -Eiq '<!doctype|<html'; then
    return 1
  fi
  # Must start with JSON object brace (ignoring leading whitespace)
  if ! tr -d '\r\n' < "$body_file" 2>/dev/null | grep -Eq '^[[:space:]]*\{'; then
    return 1
  fi
  # Must contain recognizable CairnOS /api/session JSON fields
  if grep -Eq '"(authenticated|auth_enabled|brand|capabilities|setup_required|needs_onboarding)"[[:space:]]*:' "$body_file" 2>/dev/null; then
    return 0
  fi
  return 1
}

probe_cairnos_router_session() {
  local base_url="$1"
  local tmp_dir="${2:-${TMP_DIR:-/tmp}}"
  case "$base_url" in
    http://*|https://*) ;;
    *) return 1 ;;
  esac
  local clean_url="${base_url%/}"
  local body_file=""
  body_file="$(mktemp "${tmp_dir}/router-session-probe.XXXXXX")" || return 1
  local http_code=""
  # Deliberately omit -L (no redirects) and enforce strict connect/max-time bounds
  http_code="$(curl -sS --connect-timeout 3 --max-time "${CURL_PROBE_MAX_TIME}" -o "$body_file" -w '%{http_code}' "${clean_url}/api/session" 2>/dev/null || true)"
  local ok="1"
  if [[ "$http_code" == "200" ]] && is_valid_cairnos_session_body "$body_file"; then
    ok="0"
  fi
  rm -f "$body_file"
  return "$ok"
}

# Parse RFC1918 /24 proxy_cidrs from `easytier-cli route` table output and emit canonical `.1` gateway IPs.
# Strictly filters to RFC1918 /24 network prefixes (x.y.z.0/24) in the `proxy_cidrs` column only.
# Uses POSIX/mawk-compatible regex (no {m,n} interval quantifiers) and rejects leading-zero octets (octal SSRF).
parse_rfc1918_slash24_gateways_from_route() {
  local preferred_ipv4="${1:-}"
  awk -v pref_ip="$preferred_ipv4" '
    function trim(s) {
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", s)
      return s
    }
    function is_valid_octet(s) {
      if (s !~ /^[0-9]+$/) return 0
      if (length(s) > 3) return 0
      if (length(s) > 1 && substr(s, 1, 1) == "0") return 0
      if ((s + 0) > 255) return 0
      return 1
    }
    function parse_rfc1918_slash24_gw(cidr,    parts, octs, o1, o2, o3) {
      if (cidr !~ /^[0-9]+\.[0-9]+\.[0-9]+\.0\/24$/) return ""
      split(cidr, parts, "/")
      split(parts[1], octs, ".")
      if (!is_valid_octet(octs[1]) || !is_valid_octet(octs[2]) || !is_valid_octet(octs[3])) return ""
      o1 = octs[1] + 0; o2 = octs[2] + 0; o3 = octs[3] + 0
      if (o1 == 10 || (o1 == 172 && o2 >= 16 && o2 <= 31) || (o1 == 192 && o2 == 168)) {
        return sprintf("%d.%d.%d.1", o1, o2, o3)
      }
      return ""
    }
    BEGIN {
      FS = "|"
      ip_col = 0
      proxy_col = 0
      pref_n = 0
      other_n = 0
    }
    /^\|/ {
      if (proxy_col == 0) {
        for (i = 1; i <= NF; i++) {
          h = tolower(trim($i))
          if (h == "ipv4") ip_col = i
          if (h == "proxy_cidrs") proxy_col = i
        }
        next
      }
      if (proxy_col > NF) next
      row_ip = (ip_col > 0 && ip_col <= NF) ? trim($ip_col) : ""
      sub(/\/.*/, "", row_ip)
      raw_cidrs = trim($proxy_col)
      if (raw_cidrs == "" || raw_cidrs == "-" || tolower(raw_cidrs) == "none") next
      n = split(raw_cidrs, items, /[,[:space:]]+/)
      for (j = 1; j <= n; j++) {
        gw = parse_rfc1918_slash24_gw(trim(items[j]))
        if (gw == "") continue
        if (pref_ip != "" && row_ip == pref_ip) {
          if (!(gw in seen_pref)) {
            seen_pref[gw] = 1
            pref_list[++pref_n] = gw
          }
        } else {
          if (!(gw in seen_other)) {
            seen_other[gw] = 1
            other_list[++other_n] = gw
          }
        }
      }
    }
    END {
      for (i = 1; i <= pref_n; i++) {
        gw = pref_list[i]
        if (!(gw in printed)) {
          printed[gw] = 1
          print gw
        }
      }
      for (i = 1; i <= other_n; i++) {
        gw = other_list[i]
        if (!(gw in printed)) {
          printed[gw] = 1
          print gw
        }
      }
    }
  '
}

# Parse online non-local private IPv4 peers from `easytier-cli route` table output.
# Used as a Level-2 fallback when proxy_cidrs is empty (e.g., router in running_egress_only mode).
# Strictly allows RFC1918 and CGNAT (100.64.0.0/10) canonical IPv4s and rejects leading-zero octets.
parse_easytier_peer_ipv4s_from_route() {
  local exclude_ip="${1:-}"
  awk -v ex_ip="$exclude_ip" '
    function trim(s) {
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", s)
      return s
    }
    function is_valid_octet(s) {
      if (s !~ /^[0-9]+$/) return 0
      if (length(s) > 3) return 0
      if (length(s) > 1 && substr(s, 1, 1) == "0") return 0
      if ((s + 0) > 255) return 0
      return 1
    }
    function parse_private_ipv4(raw,    ip, octs, o1, o2, o3, o4) {
      ip = raw
      sub(/\/.*/, "", ip)
      if (ip !~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/) return ""
      split(ip, octs, ".")
      if (!is_valid_octet(octs[1]) || !is_valid_octet(octs[2]) || !is_valid_octet(octs[3]) || !is_valid_octet(octs[4])) return ""
      o1 = octs[1] + 0; o2 = octs[2] + 0; o3 = octs[3] + 0; o4 = octs[4] + 0
      if (o1 == 10 || (o1 == 172 && o2 >= 16 && o2 <= 31) || (o1 == 192 && o2 == 168) || (o1 == 100 && o2 >= 64 && o2 <= 127)) {
        return sprintf("%d.%d.%d.%d", o1, o2, o3, o4)
      }
      return ""
    }
    BEGIN {
      FS = "|"
      ip_col = 0
      cost_col = 0
      nh_ip_col = 0
      nh_host_col = 0
      count = 0
    }
    /^\|/ {
      if (ip_col == 0) {
        for (i = 1; i <= NF; i++) {
          h = tolower(trim($i))
          if (h == "ipv4") ip_col = i
          if (h == "cost") cost_col = i
          if (h == "next_hop_ipv4") nh_ip_col = i
          if (h == "next_hop_hostname") nh_host_col = i
        }
        next
      }
      if (ip_col > NF) next
      if (cost_col > 0 && cost_col <= NF && tolower(trim($cost_col)) == "local") next
      if (nh_ip_col > 0 && nh_ip_col <= NF && tolower(trim($nh_ip_col)) == "local") next
      if (nh_host_col > 0 && nh_host_col <= NF && tolower(trim($nh_host_col)) == "local") next
      peer_ip = parse_private_ipv4(trim($ip_col))
      if (peer_ip == "" || (ex_ip != "" && peer_ip == ex_ip)) next
      if (!(peer_ip in seen)) {
        seen[peer_ip] = 1
        print peer_ip
        count++
        if (count >= 16) exit
      }
    }
  '
}

probe_candidate_ips_for_router() {
  local orig_scheme="$1"
  local orig_port="$2"
  local candidates="$3"
  local label="$4"
  local tmp_dir="$5"
  local cand_ip=""

  while IFS= read -r cand_ip; do
    if [[ -z "$cand_ip" ]]; then
      continue
    fi
    local probe_urls=()
    if [[ -n "$orig_port" ]]; then
      probe_urls+=("${orig_scheme}://${cand_ip}:${orig_port}")
      if [[ "$orig_scheme" == "http" && "$orig_port" != "80" ]]; then
        probe_urls+=("http://${cand_ip}")
      fi
    else
      probe_urls+=("${orig_scheme}://${cand_ip}")
    fi
    local cand_url=""
    for cand_url in "${probe_urls[@]}"; do
      echo "  -> 探测候选${label}: ${cand_url}/api/session ..." >&2
      if probe_cairnos_router_session "$cand_url" "$tmp_dir"; then
        printf '%s' "$cand_url"
        return 0
      fi
    done
  done <<EOF
${candidates}
EOF
  return 1
}

resolve_reachable_router_url() {
  local orig_router="$1"
  local install_dir="$2"
  local tmp_dir="${3:-${TMP_DIR:-/tmp}}"

  if [[ -z "$orig_router" ]]; then
    return 0
  fi
  local orig_scheme=""
  orig_scheme="$(extract_url_scheme "$orig_router")"
  if [[ -z "$orig_scheme" ]]; then
    return 0
  fi

  if probe_cairnos_router_session "$orig_router" "$tmp_dir"; then
    return 0
  fi

  local et_cli=""
  et_cli="$(find_easytier_cli "$install_dir" || true)"
  if [[ -z "$et_cli" ]]; then
    echo "[ROUTER] 提示：当前 --router (${orig_router}) 探测 /api/session 未响应，且未找到 easytier-cli，保持原地址继续" >&2
    return 0
  fi

  echo "[ROUTER] 传入地址 ${orig_router} 当前不可达（可能路由器处于 --no-tun 代理子网或仅加密出口隧道模式），尝试从 EasyTier 路由表探测可达地址..."
  local route_out=""
  route_out="$("$et_cli" -p 127.0.0.1:15888 route 2>/dev/null || true)"
  if [[ -z "$route_out" ]]; then
    echo "[ROUTER] 未获取到 EasyTier 路由表（127.0.0.1:15888），保持原地址 ${orig_router}" >&2
    return 0
  fi

  local orig_host=""
  orig_host="$(extract_url_host "$orig_router")"
  local orig_port=""
  orig_port="$(extract_url_port "$orig_router")"
  local found_url=""

  # Level-1 fallback: RFC1918 /24 proxy_cidrs gateways
  local candidates=""
  candidates="$(printf '%s\n' "$route_out" | parse_rfc1918_slash24_gateways_from_route "$orig_host" || true)"
  if [[ -n "$candidates" ]]; then
    found_url="$(probe_candidate_ips_for_router "$orig_scheme" "$orig_port" "$candidates" " LAN 网关" "$tmp_dir" || true)"
    if [[ -n "$found_url" ]]; then
      echo "[ROUTER] [OK] 已验证 CairnOS 路由器（GET ${found_url}/api/session HTTP 200），自动回退配对地址：${orig_router} -> ${found_url}"
      ROUTER="$found_url"
      return 0
    fi
  fi

  # Level-2 fallback: online non-local EasyTier virtual peer IPv4s (e.g., running_egress_only mode)
  local peer_candidates=""
  peer_candidates="$(printf '%s\n' "$route_out" | parse_easytier_peer_ipv4s_from_route "$orig_host" || true)"
  if [[ -n "$peer_candidates" ]]; then
    echo "[ROUTER] proxy_cidrs 未命中，尝试二级回退：探测 EasyTier 在线对端虚拟 IP..."
    found_url="$(probe_candidate_ips_for_router "$orig_scheme" "$orig_port" "$peer_candidates" "隧道对端" "$tmp_dir" || true)"
    if [[ -n "$found_url" ]]; then
      echo "[ROUTER] [OK] 已验证 CairnOS 路由器加密直连隧道地址（GET ${found_url}/api/session HTTP 200），自动回退配对地址：${orig_router} -> ${found_url}"
      ROUTER="$found_url"
      return 0
    fi
  fi

  echo "[ROUTER] 所有候选地址均未通过 CairnOS /api/session 校验，保持原地址 ${orig_router}（绝不向未验证地址发送配对码）" >&2
  return 0
}

json_escape_str() {
  printf '%s' "${1:-}" | tr -d '[:cntrl:]' | sed 's/\\/\\\\/g; s/"/\\"/g'
}

redact_sensitive_lines() {
  sed -E \
    -e 's/(--(mesh-secret|pair-code|token)[[:space:]=]+)"[^"]*"/\1"****"/g' \
    -e "s/(--(mesh-secret|pair-code|token)[[:space:]=]+)'[^']*'/\1'****'/g" \
    -e 's/(--(mesh-secret|pair-code|token)[[:space:]=]+)[^[:space:]"'\'']+/\1****/g' \
    -e 's/(cairntransit:\/\/)[^[:space:]"'\'']+/\1****/g' \
    -e 's/(ET_NETWORK_SECRET=)"[^"]*"/\1"****"/g' \
    -e "s/(ET_NETWORK_SECRET=)'[^']*'/\1'****'/g" \
    -e 's/(ET_NETWORK_SECRET=)[^[:space:]]+/\1****/g' \
    -e 's/(Bearer[[:space:]]+)[^[:space:]"'\'']+/\1****/g'
}

is_pair_code_expired_output() {
  local text="${1:-}"
  if [[ -z "$text" ]]; then
    return 1
  fi
  if printf '%s\n' "$text" | grep -Eiq '(http[[:space:]]*(400|401)|status[[:space:]:=]*(400|401)|"code"[[:space:]]*:[[:space:]]*(400|401)|400[[:space:]]+bad[[:space:]]+request|401[[:space:]]+unauthorized|expired|invalid[[:space:]_-]*(pair|code|token)?|配对码.*(过期|无效)|已过期|无效的配对码)'; then
    return 0
  fi
  return 1
}

parse_doctor_cli_ready_count() {
  local text="${1:-}"
  local cnt=""
  cnt="$(printf '%s\n' "$text" | awk '
    /就绪引擎数/ {
      if (match($0, /[0-9]+/)) {
        print substr($0, RSTART, RLENGTH)
        exit
      }
    }
    /ready_engines=/ {
      s = $0
      sub(/.*ready_engines=/, "", s)
      if (match(s, /^[0-9]+/)) {
        print substr(s, RSTART, RLENGTH)
        exit
      }
    }
  ' 2>/dev/null || true)"
  case "$cnt" in
    ''|*[!0-9]*) printf '%s' "0" ;;
    *) printf '%s' "$cnt" ;;
  esac
}

probe_router_http_status() {
  local base_url="${1:-}"
  case "$base_url" in
    http://*|https://*) ;;
    *) printf '%s' "0"; return 0 ;;
  esac
  local clean_url="${base_url%/}"
  local code=""
  code="$(curl -sS --connect-timeout 3 --max-time "${CURL_PROBE_MAX_TIME}" -o /dev/null -w '%{http_code}' "${clean_url}/api/session" 2>/dev/null || true)"
  case "$code" in
    [1-9][0-9][0-9]) printf '%s' "$code" ;;
    *) printf '%s' "0" ;;
  esac
}

detect_current_mesh_ip() {
  if ! command -v ip >/dev/null 2>&1; then
    printf '%s' ""
    return 0
  fi
  local found=""
  found="$(ip -4 -o addr show 2>/dev/null | detect_mesh_ip_from_lines || true)"
  if [[ -n "$found" ]]; then
    printf '%s' "$found" | awk '{print $2}'
    return 0
  fi
  printf '%s' ""
}

detect_port_conflicts_from_ss() {
  local agent_port="${1:-18620}"
  local ss_out="${2:-}"
  if [[ -z "$ss_out" ]]; then
    printf '%s' "false"
    return 0
  fi
  local has_conflict=""
  has_conflict="$(printf '%s\n' "$ss_out" | awk -v aport="$agent_port" '
    {
      line = $0
      local_addr = $4
      if (local_addr == "" || local_addr == "Local") next
      port = local_addr
      sub(/.*:/, "", port)
      if (port == "15888") {
        if (line ~ /users:\(\(/ && line !~ /easytier/) {
          print "true"
          exit
        }
      }
      if (port == aport) {
        if (line ~ /users:\(\(/ && line !~ /cairn-compute/) {
          print "true"
          exit
        }
      }
    }
  ' 2>/dev/null || true)"
  if [[ "$has_conflict" == "true" ]]; then
    printf '%s' "true"
  else
    printf '%s' "false"
  fi
}

detect_compute_port_conflicts() {
  local agent_port="${1:-18620}"
  if ! command -v ss >/dev/null 2>&1; then
    printf '%s' "false"
    return 0
  fi
  local ss_out=""
  ss_out="$(ss -H -lntp 2>/dev/null || ss -lntp 2>/dev/null || true)"
  detect_port_conflicts_from_ss "$agent_port" "$ss_out"
}

emit_compute_json_report() {
  local network_ok="${1:-false}"
  local paired="${2:-false}"
  local mesh_ip="${3:-}"
  local router_url="${4:-}"
  local router_http_status="${5:-0}"
  local port_conflicts="${6:-false}"
  local cli_ready_count="${7:-0}"
  local error_code="${8:-}"

  case "$network_ok" in true|false) ;; *) network_ok="false" ;; esac
  case "$paired" in true|false) ;; *) paired="false" ;; esac
  case "$port_conflicts" in true|false) ;; *) port_conflicts="false" ;; esac
  case "$router_http_status" in ''|*[!0-9]*) router_http_status="0" ;; esac
  case "$cli_ready_count" in ''|*[!0-9]*) cli_ready_count="0" ;; esac

  local cli_note="底座已就绪，按需登录官方 CLI 即可"
  if [[ "$paired" != "true" ]]; then
    cli_note="尚未完成路由器配对"
  elif [[ "$cli_ready_count" -gt 0 ]]; then
    cli_note="底座与官方 CLI 均已就绪"
  fi

  local err_frag=""
  if [[ -n "$error_code" ]]; then
    err_frag=",\"error_code\":\"$(json_escape_str "$error_code")\""
  fi

  printf 'JSON_REPORT={"component":"compute","network_ok":%s,"paired":%s,"mesh_ip":"%s","router_url":"%s","router_http_status":%s,"port_conflicts":%s,"cli_ready_count":%s,"cli_note":"%s"%s}\n' \
    "$network_ok" \
    "$paired" \
    "$(json_escape_str "$mesh_ip")" \
    "$(json_escape_str "$router_url")" \
    "$router_http_status" \
    "$port_conflicts" \
    "$cli_ready_count" \
    "$(json_escape_str "$cli_note")" \
    "$err_frag"
}

run_agent_init_and_verify() {
  local target_bin="$1"
  local os_name="$2"
  local uid_val="$3"
  shift 3
  local init_args=("$@")

  local init_log=""
  init_log="$(mktemp "${TMP_DIR:-/tmp}/cairn-init.XXXXXX")"
  local init_rc=0
  "$target_bin" "${init_args[@]}" > "$init_log" 2>&1 || init_rc=$?
  local init_out=""
  init_out="$(cat "$init_log" 2>/dev/null || true)"
  rm -f "$init_log"

  if [[ -n "$init_out" ]]; then
    printf '%s\n' "$init_out" | redact_sensitive_lines
  fi

  local cur_mesh_ip=""
  cur_mesh_ip="$(detect_current_mesh_ip)"
  local port_conflicts="false"
  port_conflicts="$(detect_compute_port_conflicts "$PORT")"

  if [[ "$init_rc" -ne 0 ]]; then
    local http_status="0"
    http_status="$(probe_router_http_status "$ROUTER")"
    local net_ok="false"
    [[ "$http_status" == "200" ]] && net_ok="true"
    local err_code="ERR_INIT_FAILED"
    if [[ -n "$PAIR_CODE" ]] && is_pair_code_expired_output "$init_out"; then
      err_code="ERR_PAIR_CODE_EXPIRED"
      echo "[ERROR] ERR_PAIR_CODE_EXPIRED: 配对码已过期或无效（5 分钟有效），请回路由器刷新配对码后重试" >&2
    fi
    emit_compute_json_report "$net_ok" "false" "$cur_mesh_ip" "$ROUTER" "$http_status" "$port_conflicts" "0" "$err_code"
    return "$init_rc"
  fi

  local doc_log=""
  doc_log="$(mktemp "${TMP_DIR:-/tmp}/cairn-doctor.XXXXXX")"
  "$target_bin" doctor > "$doc_log" 2>&1 || true
  local doc_out=""
  doc_out="$(cat "$doc_log" 2>/dev/null || true)"
  rm -f "$doc_log"

  if [[ -n "$doc_out" ]]; then
    printf '%s\n' "$doc_out" | redact_sensitive_lines
  fi

  if [[ "$NO_SERVICE" != "1" && "$os_name" == "linux" ]] && command -v systemctl >/dev/null 2>&1; then
    install_and_restart_compute_service "$target_bin" "$uid_val"
  fi

  local cli_ready="0"
  cli_ready="$(parse_doctor_cli_ready_count "$doc_out")"
  local http_status="0"
  http_status="$(probe_router_http_status "$ROUTER")"
  if [[ "$http_status" == "0" ]] && printf '%s\n' "$doc_out" | grep -Fq "路由器连通 : [OK]"; then
    http_status="200"
  fi
  local net_ok="false"
  [[ "$http_status" == "200" ]] && net_ok="true"
  port_conflicts="$(detect_compute_port_conflicts "$PORT")"

  emit_compute_json_report "$net_ok" "true" "$cur_mesh_ip" "$ROUTER" "$http_status" "$port_conflicts" "$cli_ready" ""
  return 0
}

setup_easytier_mesh() {
  local os_name="$1"
  local arch_raw="$2"
  local install_dir="$3"
  local tmp_dir="$4"

  if [[ -z "$MESH_NAME" && -z "$MESH_SECRET" ]]; then
    return 0
  fi
  if [[ -z "$MESH_NAME" || -z "$MESH_SECRET" ]]; then
    echo "[ERROR] --mesh-name 与 --mesh-secret 必须同时传入" >&2
    exit 1
  fi
  if [[ "$os_name" != "linux" ]]; then
    echo "[WARN] EasyTier 自动组网联动仅支持 Linux（当前系统: ${os_name}），跳过" >&2
    return 0
  fi

  validate_no_newlines "--mesh-name" "$MESH_NAME"
  validate_no_newlines "--mesh-secret" "$MESH_SECRET"

  local et_arch
  et_arch="$(map_easytier_arch "$arch_raw")"
  local et_bin="${install_dir}/easytier-core"

  local uid_val
  uid_val="$(current_uid)"
  local is_system="0"
  local env_file=""
  local unit_file=""
  if [[ "$uid_val" -eq 0 ]]; then
    is_system="1"
    env_file="/etc/cairn-compute-agent/easytier.env"
    unit_file="/etc/systemd/system/cairn-easytier.service"
  else
    is_system="0"
    env_file="${HOME}/.config/cairn-compute-agent/easytier.env"
    unit_file="${HOME}/.config/systemd/user/cairn-easytier.service"
  fi

  echo "[MESH] 配置 EasyTier 异地组网 (network=${MESH_NAME}, secret=$(redact_secret "$MESH_SECRET"), arch=${et_arch}, KCP, compression=none)..."

  if [[ "$DRY_RUN" == "1" ]]; then
    echo "  -> [DRY-RUN] 目标二进制: ${et_bin}"
    echo "  -> [DRY-RUN] 0600 密钥环境文件: ${env_file}"
    echo "  -> [DRY-RUN] systemd 单元: ${unit_file}"
    if [[ ${#MESH_PEERS[@]} -gt 0 ]]; then
      render_easytier_service "$et_bin" "$env_file" "$is_system" "${MESH_PEERS[@]}"
    else
      render_easytier_service "$et_bin" "$env_file" "$is_system"
    fi
    return 0
  fi

  install_easytier_binary "$et_arch" "$et_bin" "$tmp_dir"
  write_easytier_env_file "$env_file" "$MESH_NAME" "$MESH_SECRET"

  local unit_dir
  unit_dir="$(dirname "$unit_file")"
  mkdir -p "$unit_dir"
  if [[ ${#MESH_PEERS[@]} -gt 0 ]]; then
    render_easytier_service "$et_bin" "$env_file" "$is_system" "${MESH_PEERS[@]}" > "$unit_file"
  else
    render_easytier_service "$et_bin" "$env_file" "$is_system" > "$unit_file"
  fi
  chmod 0644 "$unit_file"

  if command -v systemctl >/dev/null 2>&1; then
    if [[ "$is_system" == "1" ]]; then
      systemctl daemon-reload
      systemctl enable cairn-easytier.service
      systemctl restart cairn-easytier.service
    else
      systemctl --user daemon-reload
      systemctl --user enable cairn-easytier.service
      systemctl --user restart cairn-easytier.service
    fi
    echo "  -> [OK] cairn-easytier.service 已启动，等待虚拟网卡私网 IP 就绪（最多 ${CAIRN_MESH_WAIT_SEC}s）..."
    wait_for_mesh_ip "$CAIRN_MESH_WAIT_SEC"
  else
    echo "[WARN] 未检测到 systemctl，已生成服务单元 ${unit_file}，请手动拉起 easytier-core" >&2
  fi
}

ensure_compute_agent_unit_env() {
  local unit_file="$1"
  if [[ -f "$unit_file" ]] && ! grep -q 'GEMINI_CLI_TRUST_WORKSPACE=true' "$unit_file" 2>/dev/null; then
    local tmp_unit="${unit_file}.tmp.$$"
    if awk '/^ExecStart=/ && !done { print "Environment=GEMINI_CLI_TRUST_WORKSPACE=true"; done=1 } { print }' "$unit_file" > "$tmp_unit" && mv "$tmp_unit" "$unit_file"; then
      return 0
    fi
  fi
  return 1
}

install_and_restart_compute_service() {
  local target_bin="$1"
  local uid_val="${2:-$(current_uid)}"
  "$target_bin" install-service
  if [[ "$uid_val" -eq 0 ]]; then
    if ensure_compute_agent_unit_env "/etc/systemd/system/cairn-compute-agent.service"; then
      systemctl daemon-reload
    fi
    systemctl restart cairn-compute-agent.service
  else
    if ensure_compute_agent_unit_env "${HOME}/.config/systemd/user/cairn-compute-agent.service"; then
      systemctl --user daemon-reload
    fi
    systemctl --user restart cairn-compute-agent.service
  fi
}

parse_args() {
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --router)           require_arg "$@"; validate_no_newlines "$1" "$2"; ROUTER="$2"; shift 2 ;;
      --pair-code)        require_arg "$@"; validate_no_newlines "$1" "$2"; PAIR_CODE="$2"; shift 2 ;;
      --token)            require_arg "$@"; validate_no_newlines "$1" "$2"; TOKEN="$2"; shift 2 ;;
      --node-name)        require_arg "$@"; validate_no_newlines "$1" "$2"; NODE_NAME="$2"; shift 2 ;;
      --bind)             require_arg "$@"; validate_no_newlines "$1" "$2"; BIND_IP="$2"; shift 2 ;;
      --port)             require_arg "$@"; validate_no_newlines "$1" "$2"; PORT="$2"; shift 2 ;;
      --mesh-name)        require_arg "$@"; validate_no_newlines "$1" "$2"; MESH_NAME="$2"; shift 2 ;;
      --mesh-secret)      require_arg "$@"; validate_no_newlines "$1" "$2"; MESH_SECRET="$2"; shift 2 ;;
      --mesh-peers)       require_arg "$@"; append_mesh_peers "$2"; shift 2 ;;
      --easytier-version) require_arg "$@"; validate_no_newlines "$1" "$2"; EASYTIER_VERSION="$2"; shift 2 ;;
      --mirror)           require_arg "$@"; validate_no_newlines "$1" "$2"; MIRROR="$2"; MIRROR_EXPLICIT="1"; shift 2 ;;
      --version)          require_arg "$@"; validate_no_newlines "$1" "$2"; VERSION="$2"; shift 2 ;;
      --no-service)       NO_SERVICE="1"; shift ;;
      --dry-run)          DRY_RUN="1"; shift ;;
      -h|--help)          usage; exit 0 ;;
      *)                  echo "[ERROR] 未知参数: $1" >&2; usage; exit 1 ;;
    esac
  done
}

main() {
  parse_args "$@"

  local os_name
  os_name="${CAIRN_TEST_OS:-$(uname -s | tr '[:upper:]' '[:lower:]')}"
  if [[ "$os_name" != "linux" && "$os_name" != "darwin" ]]; then
    echo "[ERROR] 不支持的操作系统: ${os_name}（仅支持 linux / darwin）" >&2
    exit 1
  fi

  local arch_raw
  arch_raw="${CAIRN_TEST_ARCH:-$(uname -m)}"
  local arch=""
  case "$arch_raw" in
    x86_64|amd64)   arch="amd64" ;;
    aarch64|arm64)  arch="arm64" ;;
    *)
      echo "[ERROR] 不支持的 CPU 架构: ${arch_raw}（仅支持 amd64 / arm64）" >&2
      exit 1
      ;;
  esac

  local uid_val
  uid_val="$(current_uid)"
  local install_dir=""
  if [[ "$uid_val" -eq 0 ]]; then
    install_dir="/usr/local/bin"
  else
    install_dir="${HOME}/.local/bin"
  fi
  local target_bin="${install_dir}/cairn-compute-agent"

  # Step 0: Low-RAM OOM swap guard (Linux root, <= 2048 MiB, no active swap)
  ensure_low_mem_swap "$os_name"

  local bin_name="cairn-compute-agent-${os_name}-${arch}"
  local base_url=""
  local explicit_mirror
  explicit_mirror="$(resolve_explicit_mirror)"
  local fallback_mirror
  fallback_mirror="$(resolve_fallback_mirror)"
  local r2_fallback_mirror
  r2_fallback_mirror="$(resolve_r2_fallback_mirror)"
  if [[ -n "$explicit_mirror" ]]; then
    base_url="$explicit_mirror"
  elif [[ "$VERSION" == "latest" ]]; then
    base_url="https://github.com/${REPO}/releases/latest/download"
  else
    base_url="https://github.com/${REPO}/releases/download/${VERSION}"
  fi

  local tmp_dir=""
  if [[ "$DRY_RUN" == "1" ]]; then
    local fallback_label="(已禁用)"
    if [[ -n "$fallback_mirror" ]]; then
      fallback_label="${fallback_mirror}/${bin_name}"
    fi
    local r2_label="(已禁用)"
    if [[ -n "$r2_fallback_mirror" ]]; then
      r2_label="${r2_fallback_mirror}/${bin_name}"
    fi
    echo "[DRY-RUN] 平台: ${os_name}/${arch} | 下载源: ${base_url}/${bin_name} | 备源: ${fallback_label} | R2备源: ${r2_label} | 目标: ${target_bin}"
    echo "[DRY-RUN] 参数摘要: router=${ROUTER:-"(未配置)"} pair_code=$(redact_secret "$PAIR_CODE") token=$(redact_secret "$TOKEN") mesh_name=${MESH_NAME:-"(未配置)"} mesh_secret=$(redact_secret "$MESH_SECRET")"
    setup_easytier_mesh "$os_name" "$arch_raw" "$install_dir" ""
    return 0
  fi

  if [[ "$uid_val" -ne 0 ]]; then
    mkdir -p "$install_dir"
  fi

  TMP_DIR="$(mktemp -d)"
  trap 'if [[ -n "${TMP_DIR:-}" ]]; then rm -rf "$TMP_DIR"; fi' EXIT

  # Optional EasyTier mesh setup before agent init so virtual NIC IP is ready
  setup_easytier_mesh "$os_name" "$arch_raw" "$install_dir" "$TMP_DIR"

  echo "[1/4] 下载 ${bin_name} 与 SHA256SUMS.txt ..."
  download_compute_agent_and_sums "$bin_name" "$TMP_DIR" "$base_url" "$fallback_mirror" "$r2_fallback_mirror"

  echo "[2/4] 校验 SHA-256 完整性..."
  local expected_hash
  expected_hash="$(tr -d '\r' < "${TMP_DIR}/SHA256SUMS.txt" | grep -E "(^|[[:space:]*/])${bin_name}$" | awk '{print $1}' | head -n 1)"
  if [[ -z "$expected_hash" ]]; then
    echo "[ERROR] SHA256SUMS.txt 中未找到 ${bin_name} 的校验记录" >&2
    exit 1
  fi
  if ! printf '%s\n' "$expected_hash" | grep -Eq '^[0-9a-fA-F]{64}$'; then
    echo "[ERROR] SHA256SUMS.txt 中的校验值格式非法: ${expected_hash}" >&2
    exit 1
  fi

  local actual_hash=""
  if command -v sha256sum >/dev/null 2>&1; then
    actual_hash="$(sha256sum "${TMP_DIR}/${bin_name}" | awk '{print $1}')"
  elif command -v shasum >/dev/null 2>&1; then
    actual_hash="$(shasum -a 256 "${TMP_DIR}/${bin_name}" | awk '{print $1}')"
  else
    echo "[ERROR] 缺少 sha256sum / shasum，无法校验完整性" >&2
    exit 1
  fi

  local actual_lower
  local expected_lower
  actual_lower="$(printf '%s' "$actual_hash" | tr '[:upper:]' '[:lower:]')"
  expected_lower="$(printf '%s' "$expected_hash" | tr '[:upper:]' '[:lower:]')"
  if [[ "$actual_lower" != "$expected_lower" ]]; then
    echo "[ERROR] SHA-256 校验不匹配！期望 ${expected_hash}，实际 ${actual_hash}" >&2
    exit 1
  fi
  echo "  -> SHA-256 校验通过 (${actual_hash})"

  install -m 0755 "${TMP_DIR}/${bin_name}" "$target_bin"
  echo "[3/4] 已安装至 ${target_bin}"

  if [[ -n "$ROUTER" && ( -n "$PAIR_CODE" || -n "$TOKEN" ) ]]; then
    resolve_reachable_router_url "$ROUTER" "$install_dir" "$TMP_DIR"

    local init_args=(init --router "$ROUTER" --port "$PORT")
    [[ -n "$PAIR_CODE" ]] && init_args+=(--pair-code "$PAIR_CODE")
    [[ -n "$TOKEN" ]] && init_args+=(--token "$TOKEN")
    [[ -n "$NODE_NAME" ]] && init_args+=(--node-name "$NODE_NAME")
    [[ -n "$BIND_IP" ]] && init_args+=(--bind "$BIND_IP")

    echo "[4/4] 初始化配置并执行体检..."
    run_agent_init_and_verify "$target_bin" "$os_name" "$uid_val" "${init_args[@]}"
  else
    echo "[4/4] 二进制已安装就绪。请运行以下命令完成配对初始化："
    echo "  ${target_bin} init --router http://<路由IP> --pair-code <8位配对码>"
    echo "  ${target_bin} doctor"
    echo "  ${target_bin} install-service"
    local cur_mesh_ip=""
    cur_mesh_ip="$(detect_current_mesh_ip)"
    local port_conflicts="false"
    port_conflicts="$(detect_compute_port_conflicts "$PORT")"
    emit_compute_json_report "false" "false" "$cur_mesh_ip" "$ROUTER" "0" "$port_conflicts" "0" ""
  fi
}

if [[ "${CAIRN_INSTALLER_LIB_ONLY:-0}" != "1" ]]; then
  main "$@"
fi
