# Code Signing Policy

Free code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org).

## Overview

This document defines the code signing policy for **CairnOS Desktop Companion (`CairnHelper`)**, hosted at `https://github.com/getcairnos/desktop`. It ensures that all officially signed Windows binaries are transparently built from public open-source code in a verifiable, reproducible, and secure manner.

## Scope of Signed Artifacts

Code signing applies strictly and exclusively to:

- **`CairnHelper.exe`** (Windows x86_64 executable) built directly from the public Go source code in `https://github.com/getcairnos/desktop`.
- **No third-party precompiled binaries or unmanaged dependencies** are bundled or signed. The executable is compiled with pure Go (`CGO_ENABLED=0`, zero external module dependencies, zero UPX or third-party packers) and embeds only source-generated Windows PE resources (`app/tools/genrsrc`).

## Build Provenance and Integrity

- **Hosted CI/CD Only**: All official signed binaries are built automatically from public commits and tags on GitHub-hosted `windows-latest` runners via the official [`.github/workflows/release.yml`](./.github/workflows/release.yml) workflow.
- **No Local Signing or Manual Uploads**: Uploading locally compiled or locally signed binaries from developer workstations is strictly prohibited.
- **Verifiable Artifact Pipeline**:
  1. Source code is checked with `go vet ./...`, unit tests (`go test -count=1 ./...`), and automated compliance checks.
  2. Windows PE resources (`rsrc_windows_amd64.syso`, icon, and `asInvoker` manifest) are regenerated from source (`app/tools/genrsrc`).
  3. The unsigned `CairnHelper.exe` is uploaded as a GitHub Actions workflow artifact (`actions/upload-artifact`) so SignPath can independently verify its GitHub-hosted runner provenance.
  4. SignPath signs the verified artifact via `signpath/github-action-submit-signing-request` and returns the signed executable.
  5. SHA-256 checksums (`SHA256SUMS.txt`) and release metadata (`latest.json`) are published alongside the release archive on GitHub Releases.

## Team Roles and Responsibilities

| Role | Members | Responsibilities |
| :--- | :--- | :--- |
| **Committers** | CairnOS Maintainers (`@getcairnos`) | Author and submit source code changes via pull requests and commits in `getcairnos/desktop`. |
| **Reviewers** | CairnOS Maintainers (`@getcairnos`) | Review code changes, verify CI status, and ensure adherence to security and open-source compliance standards. |
| **SignPath Approvers** | Designated CairnOS Maintainers (`@getcairnos`) | Verify release tags, GitHub Actions build logs, and approve code signing requests in SignPath before release publication. |

## Security and Privacy Commitments

- **Zero Malware / Zero Adware / Zero PUP**: CairnHelper contains no malicious code, spyware, adware, cryptocurrency miners, or Potentially Unwanted Programs (PUPs).
- **Least Privilege**: CairnHelper declares `asInvoker` in its Windows application manifest and operates within standard user permissions unless an explicit user-initiated administrative action is required.
- **Transparency & Privacy**: The application is 100% open source under the [MIT License](./LICENSE). It does not collect covert telemetry or transmit personal data to third-party servers. All LAN discovery, router pairing, and configuration synchronization actions are transparent and initiated by the user.
- **Vulnerability Disclosure**: Any security issue or suspected signing abuse should be reported immediately following [SECURITY.md](./SECURITY.md).

---

## 中文摘要

- **签名致谢**：本项目免费代码签名由 [SignPath.io](https://signpath.io) 提供，证书由 [SignPath Foundation](https://signpath.org) 签发（`Free code signing provided by SignPath.io, certificate by SignPath Foundation.`）。
- **签名范围**：仅限由 `https://github.com/getcairnos/desktop` 公开源码通过官方 GitHub Actions（`windows-latest` 托管 Runner）自动编译生成的 `CairnHelper.exe`，不包含任何第三方预编译二进制或未托管依赖。
- **构建溯源**：所有正式签名产物均在 GitHub 托管环境从公开提交确定性构建（含源码生成 PE 资源与零 UPX 加壳），严禁从开发者本地电脑上传已签名二进制。
- **团队角色**：Committers、Reviewers 与 SignPath Approvers 均由 CairnOS Maintainers 团队成员担任，严格履行代码审查与发布审批职责。
- **安全与隐私承诺**：无恶意代码、无广告软件/流氓软件（PUP），遵守最小权限（`asInvoker`）与开源透明原则；安全漏洞披露流程详见 [SECURITY.md](./SECURITY.md)。
