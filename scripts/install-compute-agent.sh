#!/usr/bin/env bash
set -euo pipefail

# CairnOS Headless Linux CLI Compute Agent Installer
# 100% pure-white official installer: auto-detects arch, verifies SHA-256,
# initializes pairing, runs doctor check, and registers systemd service.

REPO="getcairnos/desktop"
MIRROR=""
VERSION="latest"
ROUTER=""
PAIR_CODE=""
TOKEN=""
NODE_NAME=""
BIND_IP=""
PORT="18620"
NO_SERVICE="0"

usage() {
  cat <<'EOF'
用法:
  curl -fsSL https://raw.githubusercontent.com/getcairnos/desktop/main/scripts/install-compute-agent.sh | bash -s -- \
    --router http://10.126.126.1 --pair-code ABCD-EFGH

可选参数:
  --router <URL>       成蹊路由器地址（必填，例如 http://10.126.126.1）
  --pair-code <CODE>   路由器配对码（与 --token 二选一）
  --token <TOKEN>      已有 HostToken（与 --pair-code 二选一）
  --node-name <NAME>   节点名称（默认主机名）
  --bind <IP>          网关私网/组网监听 IP（严禁 0.0.0.0 或公网 IP）
  --port <PORT>        本地 OpenAI 网关端口（默认 18620）
  --mirror <URL>       Release 下载镜像前缀（可选）
  --version <TAG>      指定版本标签（默认 latest）
  --no-service         仅安装并初始化，不自动注册 systemd 服务
EOF
}

require_arg() {
  if [[ $# -lt 2 || -z "${2:-}" ]]; then
    echo "[ERROR] 参数 $1 缺少值" >&2
    exit 1
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --router)     require_arg "$@"; ROUTER="$2"; shift 2 ;;
    --pair-code)  require_arg "$@"; PAIR_CODE="$2"; shift 2 ;;
    --token)      require_arg "$@"; TOKEN="$2"; shift 2 ;;
    --node-name)  require_arg "$@"; NODE_NAME="$2"; shift 2 ;;
    --bind)       require_arg "$@"; BIND_IP="$2"; shift 2 ;;
    --port)       require_arg "$@"; PORT="$2"; shift 2 ;;
    --mirror)     require_arg "$@"; MIRROR="$2"; shift 2 ;;
    --version)    require_arg "$@"; VERSION="$2"; shift 2 ;;
    --no-service) NO_SERVICE="1"; shift ;;
    -h|--help)    usage; exit 0 ;;
    *)            echo "[ERROR] 未知参数: $1" >&2; usage; exit 1 ;;
  esac
done

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
if [[ "$OS" != "linux" && "$OS" != "darwin" ]]; then
  echo "[ERROR] 不支持的操作系统: $OS（仅支持 linux / darwin）" >&2
  exit 1
fi

ARCH_RAW="$(uname -m)"
case "$ARCH_RAW" in
  x86_64|amd64)   ARCH="amd64" ;;
  aarch64|arm64)  ARCH="arm64" ;;
  *)
    echo "[ERROR] 不支持的 CPU 架构: $ARCH_RAW（仅支持 amd64 / arm64）" >&2
    exit 1
    ;;
esac

BIN_NAME="cairn-compute-agent-${OS}-${ARCH}"
if [[ "$VERSION" == "latest" ]]; then
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
else
  BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
fi
if [[ -n "$MIRROR" ]]; then
  BASE_URL="${MIRROR%/}"
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

echo "[1/4] 下载 ${BIN_NAME} 与 SHA256SUMS.txt ..."
curl -fsSL "${BASE_URL}/${BIN_NAME}" -o "${TMP_DIR}/${BIN_NAME}"
curl -fsSL "${BASE_URL}/SHA256SUMS.txt" -o "${TMP_DIR}/SHA256SUMS.txt"

echo "[2/4] 校验 SHA-256 完整性..."
EXPECTED_HASH="$(tr -d '\r' < "${TMP_DIR}/SHA256SUMS.txt" | grep -E "(^|[[:space:]*/])${BIN_NAME}$" | awk '{print $1}' | head -n 1)"
if [[ -z "$EXPECTED_HASH" ]]; then
  echo "[ERROR] SHA256SUMS.txt 中未找到 ${BIN_NAME} 的校验记录" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL_HASH="$(sha256sum "${TMP_DIR}/${BIN_NAME}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL_HASH="$(shasum -a 256 "${TMP_DIR}/${BIN_NAME}" | awk '{print $1}')"
else
  echo "[ERROR] 缺少 sha256sum / shasum，无法校验完整性" >&2
  exit 1
fi

ACTUAL_LOWER="$(printf '%s' "$ACTUAL_HASH" | tr '[:upper:]' '[:lower:]')"
EXPECTED_LOWER="$(printf '%s' "$EXPECTED_HASH" | tr '[:upper:]' '[:lower:]')"
if [[ "$ACTUAL_LOWER" != "$EXPECTED_LOWER" ]]; then
  echo "[ERROR] SHA-256 校验不匹配！期望 ${EXPECTED_HASH}，实际 ${ACTUAL_HASH}" >&2
  exit 1
fi
echo "  -> SHA-256 校验通过 (${ACTUAL_HASH})"

if [[ "$(id -u)" -eq 0 ]]; then
  INSTALL_DIR="/usr/local/bin"
else
  INSTALL_DIR="${HOME}/.local/bin"
  mkdir -p "$INSTALL_DIR"
fi
TARGET_BIN="${INSTALL_DIR}/cairn-compute-agent"
install -m 0755 "${TMP_DIR}/${BIN_NAME}" "$TARGET_BIN"
echo "[3/4] 已安装至 ${TARGET_BIN}"

if [[ -n "$ROUTER" && ( -n "$PAIR_CODE" || -n "$TOKEN" ) ]]; then
  INIT_ARGS=(init --router "$ROUTER" --port "$PORT")
  [[ -n "$PAIR_CODE" ]] && INIT_ARGS+=(--pair-code "$PAIR_CODE")
  [[ -n "$TOKEN" ]] && INIT_ARGS+=(--token "$TOKEN")
  [[ -n "$NODE_NAME" ]] && INIT_ARGS+=(--node-name "$NODE_NAME")
  [[ -n "$BIND_IP" ]] && INIT_ARGS+=(--bind "$BIND_IP")

  echo "[4/4] 初始化配置并执行体检..."
  "$TARGET_BIN" "${INIT_ARGS[@]}"
  "$TARGET_BIN" doctor || true

  if [[ "$NO_SERVICE" != "1" && "$OS" == "linux" ]] && command -v systemctl >/dev/null 2>&1; then
    "$TARGET_BIN" install-service
  fi
else
  echo "[4/4] 二进制已安装就绪。请运行以下命令完成配对初始化："
  echo "  ${TARGET_BIN} init --router http://<路由IP> --pair-code <8位配对码>"
  echo "  ${TARGET_BIN} doctor"
  echo "  ${TARGET_BIN} install-service"
fi
