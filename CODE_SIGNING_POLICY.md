# Code Signing Policy

Free code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org).

## Overview

This document defines the code signing policy for **CairnOS Desktop Companion (`CairnHelper`)**, hosted at `https://github.com/getcairnos/desktop`. It ensures that all officially signed Windows binaries are transparently built from public open-source code in a verifiable, reproducible, and secure manner.

## Scope of Signed Artifacts

Code signing applies strictly and exclusively to binaries compiled directly from our own public Go source code in `https://github.com/getcairnos/desktop`:

- **`CairnHelper.exe`** — the Windows x86_64 desktop companion executable built from `./app`.
- **`CairnHelper-Setup-v*-windows-amd64.exe`** (and its unversioned release copy `CairnHelper-Setup-latest-windows-amd64.exe`) — the zero-UAC single-file Windows x86_64 installer built from `./app/cmd/setup`.
- **No third-party precompiled binaries are signed**: Both executables are compiled with pure Go (`CGO_ENABLED=0`, zero external Go module dependencies, zero UPX or third-party packers) and embed only source-generated Windows PE resources (`app/tools/genrsrc`, including `ProductName`, `FileVersion`, icon, and `asInvoker` manifest). Third-party or upstream binaries are never signed with the SignPath Foundation certificate.

## Build Provenance and Integrity

- **Hosted CI/CD Only**: All official signed binaries are built automatically from public commits and tags on GitHub-hosted `windows-latest` runners via the official [`.github/workflows/release.yml`](./.github/workflows/release.yml) workflow.
- **No Local Signing or Manual Uploads**: Uploading locally compiled or locally signed binaries from developer workstations to SignPath is strictly prohibited.
- **Verifiable Artifact Pipeline**:
  1. Source code is checked with `go vet ./...`, unit tests (`go test -count=1 ./...`), and automated compliance checks.
  2. Windows PE resources (`rsrc_windows_amd64.syso`, icon, and `asInvoker` manifest) are regenerated from source (`app/tools/genrsrc`).
  3. The unsigned `CairnHelper.exe` is uploaded as a GitHub Actions workflow artifact (`actions/upload-artifact`) so SignPath can independently verify its GitHub-hosted runner provenance, and signed via `signpath/github-action-submit-signing-request`.
  4. The zero-UAC single-file installer `CairnHelper-Setup-v*-windows-amd64.exe` is built from `./app/cmd/setup` embedding the signed `CairnHelper.exe`, uploaded as a GitHub Actions artifact, and signed via `signpath/github-action-submit-signing-request`.
  5. Every release signing request requires explicit manual approval by a designated SignPath Approver before publication.
  6. SHA-256 checksums (`SHA256SUMS.txt`) and release metadata (`latest.json`) are published alongside the release assets on GitHub Releases.

## Team Roles and Responsibilities

All team members maintain multi-factor authentication (MFA) on both GitHub and SignPath.

| Role | Members | Responsibilities |
| :--- | :--- | :--- |
| **Committers** | [CairnOS Maintainers](https://github.com/orgs/getcairnos/people) | Author and submit source code changes via pull requests and commits in `getcairnos/desktop`. |
| **Reviewers** | [CairnOS Maintainers](https://github.com/orgs/getcairnos/people) | Review code changes (including build scripts and CI workflows), verify CI status, and ensure adherence to security and open-source compliance standards. |
| **SignPath Approvers** | [Organization Owners](https://github.com/orgs/getcairnos/people?query=role%3Aowner) | Verify release tags, GitHub Actions build logs, and manually approve code signing requests in SignPath before release publication. |

## Security, Privacy, and Uninstallation Commitments

- **Zero Malware / Zero Adware / Zero PUP**: CairnHelper contains no malicious code, spyware, adware, cryptocurrency miners, or Potentially Unwanted Programs (PUPs).
- **Least Privilege**: Both `CairnHelper.exe` and `CairnHelper-Setup` declare `asInvoker` in their Windows application manifest and operate within standard user permissions without requiring UAC elevation for installation or daily use.
- **Privacy Policy**: This program will not transfer any information to other networked systems unless specifically requested by the user or the person installing or operating it. All LAN router discovery, pairing, update checks, and configuration synchronization actions are transparent and initiated or configured by the user.
- **Clean Uninstallation**: `CairnHelper-Setup` installs into the user's `%LOCALAPPDATA%\CairnHelper` directory and registers a standard Windows uninstaller entry in **Settings → Apps → Installed apps** (removing binaries, shortcuts, and autostart entries cleanly). No kernel drivers or privileged system services are installed.
- **Open Source License**: The project is 100% open source under the [MIT License](./LICENSE).
- **Vulnerability Disclosure**: Any security issue or suspected signing abuse should be reported immediately following [SECURITY.md](./SECURITY.md).

---

## 中文摘要

- **签名致谢**：本项目免费代码签名由 [SignPath.io](https://signpath.io) 提供，证书由 [SignPath Foundation](https://signpath.org) 签发（`Free code signing provided by SignPath.io, certificate by SignPath Foundation.`）。
- **签名范围**：仅限由 `https://github.com/getcairnos/desktop` 公开源码通过官方 GitHub Actions（`windows-latest` 托管 Runner）自动编译生成的 `CairnHelper.exe` 及单文件零 UAC 安装器 `CairnHelper-Setup-v*-windows-amd64.exe`，绝不签署任何第三方预编译二进制。
- **构建溯源与审批**：所有正式签名产物均在 GitHub 托管环境从公开提交确定性构建（含源码生成 PE 资源与零 UPX 加壳），且每次发布均须经指定审批人手动审批，严禁从开发者本地电脑上传签名请求。
- **团队角色**：Committers、Reviewers 与 SignPath Approvers 均由 CairnOS 组织成员与 Owners 担任，且全员开启 GitHub 与 SignPath 多因素认证（MFA）。
- **隐私与卸载承诺**：除非用户或安装/操作者明确请求，本程序不会向任何其他网络系统传输任何信息；支持通过 Windows「设置 → 应用」完整卸载，不残留驱动或系统服务；安全漏洞披露流程详见 [SECURITY.md](./SECURITY.md)。
