package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
)

const (
	MaxLocalPluginUploadBytes int64 = 64 << 20 // 64 MiB hard cap
	RouterPluginUploadPath          = "/api/plugins/upload"
)

// maxLocalPluginUploadBytes can be overridden in unit tests to verify 413 handling without allocating 64 MiB.
var maxLocalPluginUploadBytes = MaxLocalPluginUploadBytes

// PluginPushResult is returned by POST /api/plugins/push-local.
type PluginPushResult struct {
	OK             bool           `json:"ok"`
	Filename       string         `json:"filename,omitempty"`
	SHA256         string         `json:"sha256,omitempty"`
	SizeBytes      int64          `json:"size_bytes,omitempty"`
	Message        string         `json:"message,omitempty"`
	Error          string         `json:"error,omitempty"`
	Code           string         `json:"code,omitempty"`
	RouterStatus   int            `json:"router_status,omitempty"`
	RouterResponse map[string]any `json:"router_response,omitempty"`
}

func sanitizePluginArchiveName(raw string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	base := strings.TrimSpace(path.Base(norm))
	if base == "." || base == "/" || base == ".." {
		return ""
	}
	return base
}

func isAllowedPluginArchiveName(name string) bool {
	base := sanitizePluginArchiveName(name)
	low := strings.ToLower(base)
	switch {
	case strings.HasSuffix(low, ".tar.gz"):
		return len(base) > len(".tar.gz")
	case strings.HasSuffix(low, ".tgz"):
		return len(base) > len(".tgz")
	default:
		return false
	}
}

func hasGzipMagic(header []byte) bool {
	return len(header) >= 2 && header[0] == 0x1f && header[1] == 0x8b
}

func newPluginPushHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	transport := &http.Transport{
		Proxy: nil, // Direct connection to paired Cairn router; never bypass via proxy.
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: timeout,
		TLSHandshakeTimeout:   8 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// handlePluginPushLocal accepts an admin-only offline .tar.gz/.tgz plugin package,
// validates extension, 64 MiB hard cap, gzip magic (0x1f 0x8b), computes local SHA-256,
// and forwards it via multipart POST to the paired router's official /api/plugins/upload
// preflight endpoint with Bearer admin token.
func (wp *WebPanelServer) handlePluginPushLocal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, PluginPushResult{OK: false, Error: "method not allowed"})
		return
	}

	baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, PluginPushResult{OK: false, Code: "UNPAIRED", Error: err.Error()})
		return
	}

	// Hard RBAC lock: only admin (can_write == true) may push offline plugin packages.
	if !creds.EffectiveCanWrite() {
		writeJSON(w, http.StatusForbidden, PluginPushResult{
			OK:    false,
			Code:  "FORBIDDEN_READONLY",
			Error: "当前为普通成员只读模式，仅管理员可推送离线插件包",
		})
		return
	}

	maxBytes := maxLocalPluginUploadBytes
	if maxBytes <= 0 {
		maxBytes = MaxLocalPluginUploadBytes
	}

	// Enforce total body limit (maxBytes file + 1 MiB multipart framing headroom).
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+1024*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, PluginPushResult{
			OK:    false,
			Code:  "INVALID_MULTIPART",
			Error: "请通过 multipart/form-data 上传 .tar.gz 插件包",
		})
		return
	}

	var (
		fileName   string
		tmpPath    string
		sizeBytes  int64
		sha256Hex  string
		foundPart  bool
		magicBytes [2]byte
		magicCount int
	)

	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	for {
		part, pErr := mr.NextPart()
		if errors.Is(pErr, io.EOF) {
			break
		}
		if pErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(pErr, &maxErr) {
				writeJSON(w, http.StatusRequestEntityTooLarge, PluginPushResult{
					OK:    false,
					Code:  "FILE_TOO_LARGE",
					Error: "离线插件包超过 64 MiB 体积上限",
				})
				return
			}
			writeJSON(w, http.StatusBadRequest, PluginPushResult{
				OK:    false,
				Code:  "READ_FAILED",
				Error: "读取上传文件失败：" + pErr.Error(),
			})
			return
		}

		formName := strings.TrimSpace(part.FormName())
		if formName != "file" && formName != "package" {
			_ = part.Close()
			continue
		}

		foundPart = true
		fileName = sanitizePluginArchiveName(part.FileName())
		if !isAllowedPluginArchiveName(fileName) {
			_ = part.Close()
			writeJSON(w, http.StatusBadRequest, PluginPushResult{
				OK:       false,
				Code:     "INVALID_EXTENSION",
				Filename: fileName,
				Error:    "仅支持上传 .tar.gz 或 .tgz 格式的离线插件包",
			})
			return
		}

		tmpFile, cErr := os.CreateTemp("", "cairn-plugin-push-*.tgz")
		if cErr != nil {
			_ = part.Close()
			writeJSON(w, http.StatusInternalServerError, PluginPushResult{
				OK:    false,
				Code:  "TEMP_CREATE_FAILED",
				Error: "创建本地预检缓冲文件失败：" + cErr.Error(),
			})
			return
		}
		tmpPath = tmpFile.Name()

		hasher := sha256.New()
		buf := make([]byte, 32*1024)
		limited := io.LimitReader(part, maxBytes+1)
		for {
			n, rErr := limited.Read(buf)
			if n > 0 {
				if magicCount < 2 {
					need := 2 - magicCount
					if n < need {
						need = n
					}
					copy(magicBytes[magicCount:], buf[:need])
					magicCount += need
				}
				sizeBytes += int64(n)
				if sizeBytes > maxBytes {
					_ = tmpFile.Close()
					_ = part.Close()
					writeJSON(w, http.StatusRequestEntityTooLarge, PluginPushResult{
						OK:       false,
						Code:     "FILE_TOO_LARGE",
						Filename: fileName,
						Error:    "离线插件包超过 64 MiB 体积上限",
					})
					return
				}
				if _, wErr := tmpFile.Write(buf[:n]); wErr != nil {
					_ = tmpFile.Close()
					_ = part.Close()
					writeJSON(w, http.StatusInternalServerError, PluginPushResult{
						OK:    false,
						Code:  "TEMP_WRITE_FAILED",
						Error: "写入本地预检缓冲失败：" + wErr.Error(),
					})
					return
				}
				_, _ = hasher.Write(buf[:n])
			}
			if errors.Is(rErr, io.EOF) {
				break
			}
			if rErr != nil {
				_ = tmpFile.Close()
				_ = part.Close()
				var maxErr *http.MaxBytesError
				if errors.As(rErr, &maxErr) {
					writeJSON(w, http.StatusRequestEntityTooLarge, PluginPushResult{
						OK:       false,
						Code:     "FILE_TOO_LARGE",
						Filename: fileName,
						Error:    "离线插件包超过 64 MiB 体积上限",
					})
					return
				}
				writeJSON(w, http.StatusBadRequest, PluginPushResult{
					OK:    false,
					Code:  "READ_FAILED",
					Error: "读取插件包数据失败：" + rErr.Error(),
				})
				return
			}
		}
		_ = tmpFile.Close()
		_ = part.Close()
		sha256Hex = hex.EncodeToString(hasher.Sum(nil))
		break
	}

	if !foundPart {
		writeJSON(w, http.StatusBadRequest, PluginPushResult{
			OK:    false,
			Code:  "MISSING_FILE",
			Error: "未找到上传的插件包文件字段（file）",
		})
		return
	}

	if sizeBytes < 2 || !hasGzipMagic(magicBytes[:magicCount]) {
		writeJSON(w, http.StatusBadRequest, PluginPushResult{
			OK:        false,
			Code:      "INVALID_GZIP",
			Filename:  fileName,
			SHA256:    sha256Hex,
			SizeBytes: sizeBytes,
			Error:     "文件魔数校验失败：不是有效的 gzip（.tar.gz/.tgz）压缩包",
		})
		return
	}

	// Forward via streaming multipart POST to router's official /api/plugins/upload endpoint.
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()
	pipeDone := make(chan struct{})

	go func() {
		defer close(pipeDone)
		f, oErr := os.Open(tmpPath)
		if oErr != nil {
			_ = pw.CloseWithError(oErr)
			return
		}
		defer f.Close()

		fw, fErr := mw.CreateFormFile("file", fileName)
		if fErr != nil {
			_ = pw.CloseWithError(fErr)
			return
		}
		if _, cpErr := io.Copy(fw, f); cpErr != nil {
			_ = pw.CloseWithError(cpErr)
			return
		}
		if cErr := mw.Close(); cErr != nil {
			_ = pw.CloseWithError(cErr)
			return
		}
		_ = pw.Close()
	}()
	// LIFO defer: close pipe reader & wait for goroutine to close tmpPath handle BEFORE outer defer os.Remove(tmpPath).
	defer func() {
		_ = pr.Close()
		<-pipeDone
	}()

	reqCtx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()

	upReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(baseURL, "/")+RouterPluginUploadPath, pr)
	if err != nil {
		_ = pr.Close()
		writeJSON(w, http.StatusInternalServerError, PluginPushResult{
			OK:        false,
			Filename:  fileName,
			SHA256:    sha256Hex,
			SizeBytes: sizeBytes,
			Error:     "构造路由器上传请求失败：" + err.Error(),
		})
		return
	}
	upReq.Header.Set("Content-Type", contentType)
	upReq.Header.Set("Accept", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.McpToken))
	upReq.Header.Set("X-Cairn-Plugin-SHA256", sha256Hex)
	upReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	client := newPluginPushHTTPClient(120 * time.Second)
	resp, err := client.Do(upReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, PluginPushResult{
			OK:        false,
			Code:      "ROUTER_UNREACHABLE",
			Filename:  fileName,
			SHA256:    sha256Hex,
			SizeBytes: sizeBytes,
			Error:     "无法连接当前路由器插件接口：" + err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed map[string]any
	_ = json.Unmarshal(rawResp, &parsed)

	routerOK := resp.StatusCode >= 200 && resp.StatusCode < 300
	if parsed != nil {
		if okVal, exists := parsed["ok"]; exists {
			if b, isBool := okVal.(bool); isBool && !b {
				routerOK = false
			}
		}
	}

	if !routerOK {
		errMsg := ""
		if parsed != nil {
			if s, ok := parsed["error"].(string); ok && strings.TrimSpace(s) != "" {
				errMsg = strings.TrimSpace(s)
			} else if s, ok := parsed["message"].(string); ok && strings.TrimSpace(s) != "" {
				errMsg = strings.TrimSpace(s)
			}
		}
		if errMsg == "" {
			errMsg = fmt.Sprintf("路由器预校验未通过 (HTTP %d)", resp.StatusCode)
		}
		outStatus := resp.StatusCode
		if outStatus < 400 || outStatus > 599 {
			outStatus = http.StatusBadGateway
		}
		writeJSON(w, outStatus, PluginPushResult{
			OK:             false,
			Code:           "ROUTER_REJECTED",
			Filename:       fileName,
			SHA256:         sha256Hex,
			SizeBytes:      sizeBytes,
			Error:          errMsg,
			RouterStatus:   resp.StatusCode,
			RouterResponse: parsed,
		})
		return
	}

	msg := "离线插件包已通过路由器预校验并安装完成"
	if parsed != nil {
		if s, ok := parsed["message"].(string); ok && strings.TrimSpace(s) != "" {
			msg = strings.TrimSpace(s)
		}
	}
	writeJSON(w, http.StatusOK, PluginPushResult{
		OK:             true,
		Filename:       fileName,
		SHA256:         sha256Hex,
		SizeBytes:      sizeBytes,
		Message:        msg,
		RouterStatus:   resp.StatusCode,
		RouterResponse: parsed,
	})
}
