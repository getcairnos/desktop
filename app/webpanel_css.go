package main

const panelHeadCSS = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>成蹊电脑管家 · Cairn Host Helper</title>
<link id="brandFaviconLink" rel="icon" type="image/svg+xml" href="/favicon.svg?v=cairn1">
<link rel="alternate icon" type="image/svg+xml" href="/favicon.ico?v=cairn1">
<style>
:root {
  color-scheme: light;
  --font-sans: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", "Noto Sans SC", system-ui, sans-serif;
  --font-mono: ui-monospace, SFMono-Regular, "SF Mono", Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace;
  --bg: #f1f5f9;
  --surface: #ffffff;
  --surface-muted: #f8fafc;
  --border: #e2e8f0;
  --border-strong: #cbd5e1;
  --text: #0f172b;
  --text-2: #2d384d;
  --text-muted: #526075;
  --primary: #2563eb;
  --primary-btn: #2563eb;
  --primary-hover: #1d4ed8;
  --primary-soft: rgba(37, 99, 235, 0.11);
  --green: #30a46c;
  --green-text: #047857;
  --green-soft: rgba(4, 120, 87, 0.12);
  --warn: #ffb224;
  --warn-text: #b45309;
  --warn-soft: rgba(255, 178, 36, 0.16);
  --danger: #e5484d;
  --danger-text: #b91c1c;
  --danger-soft: rgba(229, 72, 77, 0.12);
  --input-bg: #ffffff;
  --btn-bg: #ffffff;
  --btn-hover: #f8fafc;
  --seg-bg: #e2e8f0;
  --switch-bg: #cbd5e1;
  --pill-bg: #e2e8f0;
  --pill-text: #475569;
  --radius-shell: 14px;
  --radius: 12px;
  --radius-ctrl: 8px;
  --radius-sm: 6px;
  --shadow: 0 12px 32px rgba(15, 23, 42, 0.08), 0 2px 6px rgba(15, 23, 42, 0.04);
}
* { box-sizing: border-box; }
html {
  scrollbar-gutter: stable;
  background: var(--bg);
}
html, body {
  margin: 0;
  padding: 0;
  background: var(--bg);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: 14px;
  line-height: 1.5;
  -webkit-font-smoothing: antialiased;
  text-rendering: optimizeLegibility;
}
:focus-visible {
  outline: 2px solid var(--primary);
  outline-offset: 2px;
}
.popover-stage {
  height: 100vh;
  overflow: hidden;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 18px 12px;
}
.popover-shell {
  width: 100%;
  max-width: 450px;
  height: min(680px, calc(100vh - 36px));
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius-shell);
  box-shadow: var(--shadow);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.popover-header {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 14px 18px;
  border-bottom: 1px solid var(--border);
  background: var(--surface);
}
.brand-row {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.brand-dot {
  width: 10px;
  height: 10px;
  border-radius: 999px;
  background: #94a3b8;
  flex-shrink: 0;
  box-shadow: 0 0 0 3px rgba(148, 163, 184, 0.22);
}
.brand-dot.online {
  background: var(--green);
  box-shadow: 0 0 0 3px var(--green-soft);
}
.brand-dot.warn {
  background: var(--warn);
  box-shadow: 0 0 0 3px var(--warn-soft);
}
.brand-title {
  font-size: 16.5px;
  font-weight: 700;
  color: var(--text);
  white-space: nowrap;
  letter-spacing: -0.01em;
}
.brand-ver {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
  font-size: 12px;
  color: var(--text-muted);
  background: var(--surface-muted);
  border: 1px solid var(--border);
  border-radius: 999px;
  padding: 2px 10px;
  white-space: nowrap;
}
.popover-tabs {
  flex-shrink: 0;
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 6px;
  padding: 8px 16px;
  background: var(--surface-muted);
  border-bottom: 1px solid var(--border);
}
.tab-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: 34px;
  padding: 0 10px;
  border: 1px solid transparent;
  border-radius: var(--radius-ctrl);
  background: transparent;
  color: var(--text-muted);
  font-family: var(--font-sans);
  font-size: 13.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
  transition: background 0.15s, color 0.15s, border-color 0.15s, box-shadow 0.15s;
}
.tab-btn:hover {
  color: var(--text);
  background: rgba(148, 163, 184, 0.12);
}
html:not([data-active-tab]) .tab-btn[data-tab="connect"],
html[data-active-tab="connect"] .tab-btn[data-tab="connect"],
html[data-active-tab="devices"] .tab-btn[data-tab="devices"],
html[data-active-tab="settings"] .tab-btn[data-tab="settings"] {
  background: var(--surface);
  color: var(--primary);
  border-color: var(--border);
  box-shadow: 0 1px 3px rgba(15, 23, 42, 0.06);
}
.tab-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 18px;
  height: 18px;
  padding: 0 6px;
  border-radius: 999px;
  background: var(--primary-soft);
  color: var(--primary);
  font-variant-numeric: tabular-nums;
  font-size: 12px;
  font-weight: 700;
  line-height: 1;
}
.popover-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overflow-x: hidden;
  scrollbar-gutter: stable;
  scrollbar-width: thin;
  scrollbar-color: rgba(148, 163, 184, 0.45) transparent;
  padding: 14px 16px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.popover-body::-webkit-scrollbar {
  width: 6px;
}
.popover-body::-webkit-scrollbar-track {
  background: transparent;
}
.popover-body::-webkit-scrollbar-thumb {
  background: rgba(148, 163, 184, 0.45);
  border-radius: 999px;
}
.popover-body::-webkit-scrollbar-thumb:hover {
  background: rgba(100, 116, 139, 0.65);
}
.tab-pane {
  display: none;
  flex-direction: column;
  gap: 12px;
}
html:not([data-active-tab]) .tab-pane[data-pane="connect"],
html[data-active-tab="connect"] .tab-pane[data-pane="connect"],
html[data-active-tab="devices"] .tab-pane[data-pane="devices"],
html[data-active-tab="settings"] .tab-pane[data-pane="settings"] {
  display: flex;
}
.popover-sticky-footer {
  flex-shrink: 0;
  padding: 12px 16px 14px;
  background: var(--surface);
  border-top: 1px solid var(--border);
}
.section-card {
  background: var(--surface-muted);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 12px 14px;
}
.section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 10px;
}
.section-title {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text-2);
  letter-spacing: 0.01em;
}
.pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 12px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  padding: 2px 9px;
  border-radius: 999px;
  background: var(--pill-bg);
  color: var(--pill-text);
  white-space: nowrap;
}
.pill.ok { background: var(--green-soft); color: var(--green-text); }
.pill.warn { background: var(--warn-soft); color: var(--warn-text); }
.pill.err { background: var(--danger-soft); color: var(--danger-text); }
.router-line {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.router-name {
  font-size: 14.5px;
  font-weight: 700;
  color: var(--text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.router-sub {
  font-size: 12.5px;
  color: var(--text-muted);
  margin-top: 3px;
}
.pair-box {
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px dashed var(--border);
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.pair-box.hidden { display: none; }
.input-row {
  display: flex;
  gap: 8px;
}
input[type="text"] {
  flex: 1;
  min-width: 0;
  height: 36px;
  padding: 0 11px;
  border: 1px solid var(--border-strong);
  border-radius: var(--radius-ctrl);
  background: var(--input-bg);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: 13.5px;
  outline: none;
  transition: border-color 0.15s, box-shadow 0.15s;
}
#rlPairRouterUrlInput,
#rlPairCodeInput,
#pairRouterIpInput,
#pairCodeInput,
#ucCodeInput {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
}
input[type="text"]::placeholder {
  color: var(--text-muted);
  font-family: var(--font-sans);
}
input[type="text"]:focus {
  border-color: var(--primary);
  box-shadow: 0 0 0 3px var(--primary-soft);
}
.btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: 36px;
  padding: 0 13px;
  border-radius: var(--radius-ctrl);
  border: 1px solid var(--border-strong);
  background: var(--btn-bg);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: 13.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
  transition: background 0.15s, border-color 0.15s, color 0.15s, filter 0.15s;
}
.btn:hover { background: var(--btn-hover); border-color: var(--border-strong); }
.btn:disabled { opacity: 0.55; cursor: not-allowed; }
.btn-sm { height: 30px; padding: 0 11px; font-size: 12.5px; border-radius: var(--radius-ctrl); }
.btn-primary {
  background: var(--primary-btn);
  border-color: var(--primary-btn);
  color: #ffffff;
}
.btn-primary:hover { background: var(--primary-hover); border-color: var(--primary-hover); }
.btn-cta {
  width: 100%;
  height: 44px;
  font-size: 14.5px;
  font-weight: 700;
  border-radius: var(--radius-ctrl);
  background: var(--primary-btn);
  border: 1px solid var(--primary-btn);
  color: #ffffff;
  box-shadow: 0 4px 12px rgba(37, 99, 235, 0.24);
}
.btn-cta:hover { background: var(--primary-hover); border-color: var(--primary-hover); }
.toggle-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 8px 0;
}
.toggle-row + .toggle-row {
  border-top: 1px solid var(--border);
}
.toggle-label {
  font-size: 14px;
  font-weight: 600;
  color: var(--text);
}
.toggle-desc {
  font-size: 12.5px;
  color: var(--text-muted);
  margin-top: 2px;
}
.switch {
  position: relative;
  display: inline-block;
  width: 40px;
  height: 22px;
  flex-shrink: 0;
}
.switch input { opacity: 0; width: 0; height: 0; }
.slider {
  position: absolute;
  inset: 0;
  cursor: pointer;
  background: var(--switch-bg);
  border-radius: 999px;
  transition: background 0.18s;
}
.slider:before {
  content: "";
  position: absolute;
  width: 16px;
  height: 16px;
  left: 3px;
  top: 3px;
  border-radius: 50%;
  background: #ffffff;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.2);
  transition: transform 0.18s;
}
.switch input:checked + .slider { background: var(--primary); }
.switch input:checked + .slider:before { transform: translateX(18px); }
.switch input:focus-visible + .slider {
  outline: 2px solid var(--primary);
  outline-offset: 2px;
  box-shadow: 0 0 0 3px var(--primary-soft);
}
.msg-hint {
  font-size: 12px;
  color: var(--text-muted);
  margin-top: 6px;
  min-height: 18px;
}
.msg-hint.ok { color: var(--green-text); }
.msg-hint.err { color: var(--danger-text); }
.hidden { display: none !important; }
.repair-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 10px;
  padding: 8px 11px;
  border-radius: var(--radius-ctrl);
  background: var(--warn-soft);
  border: 1px solid rgba(255, 178, 36, 0.45);
  font-size: 12.5px;
  color: var(--warn-text);
}
.repair-bar-text {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.btn-warn {
  background: #d97706;
  border-color: #d97706;
  color: #ffffff;
}
.btn-warn:hover { background: #b45309; border-color: #b45309; }
.compact-list {
  margin-top: 8px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 210px;
  overflow-y: auto;
  overflow-x: hidden;
}
.compact-row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 7px 10px;
  border-radius: var(--radius-ctrl);
  background: var(--surface);
  border: 1px solid var(--border);
  min-width: 0;
  white-space: nowrap;
}
.compact-row.active {
  border-color: rgba(37, 99, 235, 0.42);
  background: var(--primary-soft);
}
.row-dot {
  width: 8px;
  height: 8px;
  border-radius: 999px;
  background: var(--border-strong);
  flex-shrink: 0;
}
.row-dot.on { background: var(--green); }
.row-dot.warn { background: var(--warn); }
.row-dot.err { background: var(--danger); }
.row-status {
  font-size: 12px;
  color: var(--text-muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.row-status.warn { color: var(--warn-text); }
.row-name {
  flex: 1;
  min-width: 0;
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.row-ip {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
  font-size: 12px;
  color: var(--text-muted);
  background: var(--surface-muted);
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  padding: 1px 7px;
  cursor: pointer;
  flex-shrink: 0;
  transition: color 0.15s, border-color 0.15s;
}
.row-ip:hover { color: var(--primary); border-color: var(--primary); }
.btn-xs {
  height: 26px;
  padding: 0 9px;
  font-size: 12px;
  border-radius: var(--radius-sm);
  flex-shrink: 0;
}
.btn-ghost-danger {
  color: var(--danger-text);
  border-color: rgba(229, 72, 77, 0.35);
  background: var(--danger-soft);
}
.btn-ghost-danger:hover {
  background: rgba(229, 72, 77, 0.2);
  border-color: rgba(229, 72, 77, 0.5);
}
.section-head-actions {
  display: flex;
  align-items: center;
  gap: 6px;
}
.collapse-toggle {
  margin-top: 8px;
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 5px 8px;
  border: none;
  border-radius: var(--radius-ctrl);
  background: transparent;
  color: var(--text-muted);
  font-family: var(--font-sans);
  font-size: 12.5px;
  cursor: pointer;
  white-space: nowrap;
}
.collapse-toggle:hover {
  background: rgba(148, 163, 184, 0.14);
  color: var(--text);
}
.footer-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12.5px;
  color: var(--text-muted);
  padding: 2px 2px;
  white-space: nowrap;
}
.footer-meta > span {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.footer-link {
  color: var(--primary);
  text-decoration: none;
  cursor: pointer;
  background: none;
  border: none;
  padding: 0;
  font-family: var(--font-sans);
  font-size: 12.5px;
  font-weight: 600;
  white-space: nowrap;
  flex-shrink: 0;
}
.footer-link:hover { color: var(--primary-hover); text-decoration: underline; }
.rl-mode-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px solid var(--border);
}
.rl-mode-label {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.seg-group {
  display: inline-flex;
  background: var(--seg-bg);
  border-radius: var(--radius-ctrl);
  padding: 2px;
  gap: 2px;
  min-width: 0;
}
.seg-btn {
  border: none;
  background: transparent;
  color: var(--text-muted);
  font-family: var(--font-sans);
  font-size: 12.5px;
  font-weight: 600;
  padding: 5px 10px;
  border-radius: var(--radius-sm);
  cursor: pointer;
  white-space: nowrap;
  transition: background 0.15s, color 0.15s, box-shadow 0.15s;
}
.seg-btn.active {
  background: var(--surface);
  color: var(--primary);
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.08);
}
.seg-btn:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.rl-quick-wrap {
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px solid var(--border);
}
.rl-quick-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-muted);
  margin-bottom: 6px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.rl-quick-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.rl-quick-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  max-width: 100%;
  height: 30px;
  padding: 0 10px;
  border-radius: var(--radius-ctrl);
  border: 1px solid var(--border-strong);
  background: var(--surface);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: 12.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  transition: border-color 0.15s, color 0.15s, background 0.15s;
}
.rl-quick-btn:hover {
  border-color: var(--primary);
  color: var(--primary);
  background: var(--primary-soft);
}
.rl-quick-proto {
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 700;
  text-transform: uppercase;
  color: var(--text-muted);
  background: var(--surface-muted);
  border-radius: 4px;
  padding: 0 5px;
  flex-shrink: 0;
}
.rl-foot-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px dashed var(--border);
  white-space: nowrap;
}
.rl-meta {
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  color: var(--text-muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.rl-meta.ok { color: var(--green-text); }
.rl-meta.warn { color: var(--warn-text); }
.rl-meta.err { color: var(--danger-text); }
.btn-icon-del {
  width: 24px;
  height: 24px;
  padding: 0;
  border-radius: var(--radius-sm);
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-muted);
  font-size: 14px;
  line-height: 1;
  cursor: pointer;
  flex-shrink: 0;
}
.btn-icon-del:hover {
  color: var(--danger-text);
  background: var(--danger-soft);
  border-color: rgba(229, 72, 77, 0.35);
}
@media (prefers-color-scheme: dark) {
  :root {
    color-scheme: dark;
    --bg: #070708;
    --surface: #111318;
    --surface-muted: #191d26;
    --border: #283042;
    --border-strong: #374158;
    --text: #ffffff;
    --text-2: #e2e8f0;
    --text-muted: #b4bed2;
    --primary: #4d8eff;
    --primary-btn: #2f71e3;
    --primary-hover: #6fa6ff;
    --primary-soft: rgba(77, 142, 255, 0.17);
    --green: #30a46c;
    --green-text: #57c26c;
    --green-soft: rgba(48, 164, 108, 0.16);
    --warn: #ffb224;
    --warn-text: #ffc53d;
    --warn-soft: rgba(255, 178, 36, 0.16);
    --danger: #e5484d;
    --danger-text: #ff6369;
    --danger-soft: rgba(229, 72, 77, 0.16);
    --input-bg: #09090b;
    --btn-bg: #191d26;
    --btn-hover: #242a37;
    --seg-bg: #0d0f14;
    --switch-bg: #374158;
    --pill-bg: #283042;
    --pill-text: #e2e8f0;
    --shadow: 0 14px 36px -6px rgba(0, 0, 0, 0.56), 0 4px 12px rgba(0, 0, 0, 0.36);
  }
  .btn-cta {
    box-shadow: 0 4px 14px rgba(47, 113, 227, 0.32);
  }
  .compact-row.active {
    border-color: rgba(77, 142, 255, 0.45);
  }
  .seg-btn.active {
    background: var(--surface-muted);
    color: var(--primary);
  }
}
</style>
<script>
(function () {
  var valid = { connect: 1, devices: 1, settings: 1 };
  var tab = 'connect';
  try {
    var h = (window.location.hash || '').replace(/^#/, '');
    if (valid[h]) {
      tab = h;
    } else {
      var saved = window.localStorage.getItem('cairn_helper_tab');
      if (valid[saved]) tab = saved;
    }
  } catch (_) {}
  document.documentElement.setAttribute('data-active-tab', tab);
})();
</script>
</head>
`
