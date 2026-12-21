package main

const panelHeadCSS = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>AI 电脑助手</title>
<link id="brandFaviconLink" rel="icon" type="image/png" href="/favicon.png?v=cairn2">
<link rel="alternate icon" type="image/x-icon" href="/favicon.ico?v=cairn2">
<script>
(function () {
  var validThemes = { light: 1, dark: 1, system: 1 };
  var themePref = 'system';
  try {
    var savedTheme = window.localStorage.getItem('cairn_helper_theme');
    if (validThemes[savedTheme]) themePref = savedTheme;
  } catch (_) {}
  document.documentElement.setAttribute('data-theme-pref', themePref);
  if (themePref === 'light' || themePref === 'dark') {
    document.documentElement.setAttribute('data-theme', themePref);
  } else {
    document.documentElement.removeAttribute('data-theme');
  }

  var validTabs = { overview: 1, roaming: 1, ai: 1, devices: 1, settings: 1 };
  var tabAliases = { connect: 'overview' };
  var tab = 'overview';
  try {
    var h = (window.location.hash || '').replace(/^#/, '');
    if (tabAliases[h]) h = tabAliases[h];
    if (validTabs[h]) {
      tab = h;
    } else {
      var savedTab = window.localStorage.getItem('cairn_helper_tab') || '';
      if (tabAliases[savedTab]) savedTab = tabAliases[savedTab];
      if (validTabs[savedTab]) tab = savedTab;
    }
  } catch (_) {}
  document.documentElement.setAttribute('data-active-tab', tab);
})();
</script>
<style>
:root {
  color-scheme: light;
  --font-sans: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", "Noto Sans SC", system-ui, sans-serif;
  --font-mono: ui-monospace, SFMono-Regular, "SF Mono", Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace;

  /* 3-tier typography + 4px grid (ADR-016 / v1.3.8 Cairn Family Neutral Carbon scale) */
  --text-title: 14px;
  --text-action: 13px;
  --text-body: 12.5px;
  --text-badge: 11.5px;
  --h-pill: 22px;
  --h-btn: 34px;
  --radius-shell: 12px;
  --radius: 10px;
  --radius-md: 7px;

  /* Light theme tokens (1:1 aligned with Cairn Router WebUI & Browser Assistant) */
  --bg: #f1f5f9;
  --topbar-bg: rgba(255, 255, 255, 0.96);
  --card: #ffffff;
  --card-alt: #f8fafc;
  --border: #e2e8f0;
  --border-strong: #cbd5e1;
  --divider: #e2e8f0;
  --card-highlight: none;
  --card-shadow: 0 1px 2px rgba(15, 23, 43, 0.04);
  --text: #0f172b;
  --text-2: #2d384d;
  --muted: #526075;
  --primary: #2563eb;
  --primary-btn: #2563eb;
  --primary-hover: #1d4ed8;
  --primary-soft: rgba(37, 99, 235, 0.11);
  --green: #30a46c;
  --green-text: #047857;
  --green-soft: rgba(4, 120, 87, 0.12);
  --amber: #ffb224;
  --amber-text: #b45309;
  --amber-soft: rgba(255, 178, 36, 0.16);
  --red: #e5484d;
  --red-text: #b91c1c;
  --red-soft: rgba(229, 72, 77, 0.12);
  --btn-sec-bg: #f8fafc;
  --btn-hover: #e2e8f0;
  --input-bg: #ffffff;
  --seg-bg: #f1f5f9;
  --tab-active-bg: #ffffff;
  --switch-bg: #cbd5e1;
  --pill-bg: rgba(15, 23, 43, 0.05);
  --pill-border: rgba(15, 23, 43, 0.10);
  --pill-text: #475569;
  --shadow: 0 10px 30px -6px rgba(9, 9, 11, 0.14), 0 4px 12px rgba(9, 9, 11, 0.06);
}
html[data-theme="dark"] {
  color-scheme: dark;
  --bg: #09090b;
  --topbar-bg: rgba(17, 17, 20, 0.96);
  --card: #111114;
  --card-alt: #18181b;
  --border: rgba(255, 255, 255, 0.09);
  --border-strong: rgba(255, 255, 255, 0.14);
  --divider: rgba(255, 255, 255, 0.08);
  --card-highlight: none;
  --card-shadow: none;
  --text: #f4f4f5;
  --text-2: #d4d4d8;
  --muted: #a1a1aa;
  --primary: #4d8eff;
  --primary-btn: #2563eb;
  --primary-hover: #1d4ed8;
  --primary-soft: rgba(59, 130, 246, 0.15);
  --green: #30a46c;
  --green-text: #57c26c;
  --green-soft: rgba(48, 164, 108, 0.16);
  --amber: #ffb224;
  --amber-text: #ffc53d;
  --amber-soft: rgba(255, 178, 36, 0.16);
  --red: #e5484d;
  --red-text: #ff6369;
  --red-soft: rgba(229, 72, 77, 0.16);
  --btn-sec-bg: #18181b;
  --btn-hover: #27272a;
  --input-bg: #09090b;
  --seg-bg: #0c0c0e;
  --tab-active-bg: #18181b;
  --switch-bg: #3f3f46;
  --pill-bg: rgba(255, 255, 255, 0.06);
  --pill-border: rgba(255, 255, 255, 0.12);
  --pill-text: #d4d4d8;
  --shadow: 0 14px 36px -6px rgba(0, 0, 0, 0.56), 0 4px 12px rgba(0, 0, 0, 0.36);
}
@media (prefers-color-scheme: dark) {
  html:not([data-theme="light"]) {
    color-scheme: dark;
    --bg: #09090b;
    --topbar-bg: rgba(17, 17, 20, 0.96);
    --card: #111114;
    --card-alt: #18181b;
    --border: rgba(255, 255, 255, 0.09);
    --border-strong: rgba(255, 255, 255, 0.14);
    --divider: rgba(255, 255, 255, 0.08);
    --card-highlight: none;
    --card-shadow: none;
    --text: #f4f4f5;
    --text-2: #d4d4d8;
    --muted: #a1a1aa;
    --primary: #4d8eff;
    --primary-btn: #2563eb;
    --primary-hover: #1d4ed8;
    --primary-soft: rgba(59, 130, 246, 0.15);
    --green: #30a46c;
    --green-text: #57c26c;
    --green-soft: rgba(48, 164, 108, 0.16);
    --amber: #ffb224;
    --amber-text: #ffc53d;
    --amber-soft: rgba(255, 178, 36, 0.16);
    --red: #e5484d;
    --red-text: #ff6369;
    --red-soft: rgba(229, 72, 77, 0.16);
    --btn-sec-bg: #18181b;
    --btn-hover: #27272a;
    --input-bg: #09090b;
    --seg-bg: #0c0c0e;
    --tab-active-bg: #18181b;
    --switch-bg: #3f3f46;
    --pill-bg: rgba(255, 255, 255, 0.06);
    --pill-border: rgba(255, 255, 255, 0.12);
    --pill-text: #d4d4d8;
    --shadow: 0 14px 36px -6px rgba(0, 0, 0, 0.56), 0 4px 12px rgba(0, 0, 0, 0.36);
  }
}
* { box-sizing: border-box; }
html {
  height: 100%;
  background: var(--bg);
  overflow: hidden;
  scrollbar-gutter: auto;
}
html, body {
  height: 100%;
  margin: 0;
  padding: 0;
  background: var(--bg);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: var(--text-body);
  line-height: 1.48;
  overflow: hidden;
  scrollbar-gutter: auto;
  text-rendering: optimizeLegibility;
}
:focus-visible {
  outline: 2px solid var(--primary);
  outline-offset: 2px;
}
.popover-stage {
  height: 100%;
  min-height: 100%;
  overflow: hidden;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
}
.popover-shell {
  position: relative;
  width: 436px;
  max-width: 100%;
  height: min(580px, calc(100vh - 32px));
  background: var(--card);
  border: 1px solid var(--border);
  border-radius: 14px;
  box-shadow: var(--shadow);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
@media (max-width: 540px) {
  html, body {
    height: 100%;
    margin: 0;
    overflow: hidden;
    scrollbar-gutter: auto;
  }
  .popover-stage {
    padding: 0;
    min-height: 100%;
    height: 100%;
    display: flex;
    align-items: stretch;
    justify-content: stretch;
  }
  .popover-shell {
    width: 100%;
    max-width: none;
    height: 100%;
    max-height: none;
    border-radius: 0;
    border: none;
    box-shadow: none;
    display: flex;
    flex-direction: column;
  }
}
/* Merged 1-Row 44px Topbar (status dot + 5 equal tabs + theme toggle) */
.popover-header.popover-topbar {
  flex-shrink: 0;
  height: 44px;
  min-height: 44px;
  max-height: 44px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 0 8px;
  border-bottom: 1px solid var(--border);
  background: var(--topbar-bg);
  backdrop-filter: blur(8px);
}
.topbar-status-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--btn-sec-bg);
  flex-shrink: 0;
  cursor: default;
  transition: border-color 0.15s, background 0.15s;
}
.topbar-status-btn.ok {
  border-color: rgba(48, 164, 108, 0.36);
  background: var(--green-soft);
}
.topbar-status-btn.warn {
  border-color: rgba(255, 178, 36, 0.42);
  background: var(--amber-soft);
}
.topbar-status-btn.err {
  border-color: rgba(229, 72, 77, 0.42);
  background: var(--red-soft);
}
.brand-dot {
  width: 8px;
  height: 8px;
  border-radius: 999px;
  background: var(--muted);
  flex-shrink: 0;
}
.brand-dot.online { background: var(--green); }
.brand-dot.warn { background: var(--amber); }
.brand-dot.err { background: var(--red); }
.role-pill {
  min-width: 0;
  padding: 0 6px;
  justify-content: center;
}
.icon-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  padding: 0;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--btn-sec-bg);
  color: var(--text-2);
  cursor: pointer;
  flex-shrink: 0;
  transition: background 0.15s, border-color 0.15s, color 0.15s;
}
.icon-btn:hover {
  background: var(--btn-hover);
  border-color: var(--border-strong);
  color: var(--primary);
}
.icon-btn svg {
  width: 14px;
  height: 14px;
  display: block;
}
/* 5-Tab Navigation inside Merged 44px Topbar (436px single-row zero-wrap) */
.popover-tabs {
  flex: 1;
  min-width: 0;
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 2px;
  padding: 2px;
  border-radius: 8px;
  background: var(--seg-bg);
  border: 1px solid var(--border);
}
.tab-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 3px;
  min-width: 0;
  height: 26px;
  padding: 0 3px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--muted);
  font-family: var(--font-sans);
  font-size: 12px;
  font-weight: 500;
  line-height: 1;
  cursor: pointer;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  transition: background 0.16s ease, color 0.16s ease, border-color 0.16s ease;
}
.tab-btn:hover {
  color: var(--text);
  background: rgba(113, 113, 122, 0.14);
}
html:not([data-active-tab]) .tab-btn[data-tab="overview"],
html[data-active-tab="overview"] .tab-btn[data-tab="overview"],
html[data-active-tab="roaming"] .tab-btn[data-tab="roaming"],
html[data-active-tab="ai"] .tab-btn[data-tab="ai"],
html[data-active-tab="devices"] .tab-btn[data-tab="devices"],
html[data-active-tab="settings"] .tab-btn[data-tab="settings"] {
  background: var(--tab-active-bg);
  color: var(--text);
  border-color: var(--border-strong);
}
.tab-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 15px;
  height: 15px;
  padding: 0 4px;
  border-radius: 999px;
  background: var(--primary-soft);
  color: var(--primary);
  font-variant-numeric: tabular-nums;
  font-size: 10.5px;
  font-weight: 600;
  line-height: 1;
  flex-shrink: 0;
}
/* Scrollable Body (symmetric 4px custom scrollbar via both-edges gutter, zero scrollbar-width override) */
.popover-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overflow-x: hidden;
  scrollbar-gutter: stable both-edges;
  padding: 12px 10px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.popover-body::-webkit-scrollbar { width: 4px; }
.popover-body::-webkit-scrollbar-track { background: transparent; }
.popover-body::-webkit-scrollbar-thumb { background: rgba(113, 113, 122, 0.36); border-radius: 999px; }
.popover-body::-webkit-scrollbar-thumb:hover { background: rgba(113, 113, 122, 0.62); }
.tab-pane {
  display: none;
  flex-direction: column;
  gap: 10px;
}
html:not([data-active-tab]) .tab-pane[data-pane="overview"],
html[data-active-tab="overview"] .tab-pane[data-pane="overview"],
html[data-active-tab="roaming"] .tab-pane[data-pane="roaming"],
html[data-active-tab="ai"] .tab-pane[data-pane="ai"],
html[data-active-tab="devices"] .tab-pane[data-pane="devices"],
html[data-active-tab="settings"] .tab-pane[data-pane="settings"] {
  display: flex;
}
/* Cards (10px radius, clean Cairn family hairline border) */
.section-card {
  background: var(--card-alt);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 13px 14px;
  box-shadow: var(--card-shadow);
}
.section-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 8px;
  margin-bottom: 8px;
}
.section-head-title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
  max-width: 100%;
}
.section-title {
  font-size: var(--text-action);
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
}
.section-head-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
  max-width: 100%;
}
.section-head-actions .btn-xs {
  white-space: nowrap;
  flex-shrink: 0;
}
/* Strict 22px Status Pills (ADR-016, subtle 1px tonal border) */
.pill {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: var(--h-pill);
  line-height: 1;
  font-size: var(--text-badge);
  font-weight: 500;
  font-variant-numeric: tabular-nums;
  padding: 0 8px;
  border-radius: 999px;
  border: 1px solid var(--pill-border);
  background: var(--pill-bg);
  color: var(--pill-text);
  white-space: nowrap;
  flex-shrink: 0;
}
.pill.ok { background: var(--green-soft); color: var(--green-text); border-color: rgba(48, 164, 108, 0.28); }
.pill.warn { background: var(--amber-soft); color: var(--amber-text); border-color: rgba(255, 178, 36, 0.34); }
.pill.err { background: var(--red-soft); color: var(--red-text); border-color: rgba(229, 72, 77, 0.32); }
.pill.primary { background: var(--primary-soft); color: var(--primary); border-color: rgba(77, 142, 255, 0.30); }
/* Compact 1-Line Anti-Risk Banner + In-Shell Drawer */
.anti-risk-banner {
  flex-shrink: 0;
  height: 36px;
  min-height: 36px;
  max-height: 36px;
  padding: 0 8px 0 10px;
  border-radius: var(--radius);
  border: 1px solid rgba(229, 72, 77, 0.42);
  background: var(--red-soft);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  cursor: pointer;
}
.anti-risk-banner.sev-warn {
  border-color: rgba(255, 178, 36, 0.48);
  background: var(--amber-soft);
}
.anti-risk-banner.hidden { display: none; }
.anti-risk-banner-left {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.anti-risk-banner-text {
  font-size: var(--text-body);
  font-weight: 500;
  color: var(--red-text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.anti-risk-banner.sev-warn .anti-risk-banner-text {
  color: var(--amber-text);
}
.anti-risk-banner-btn {
  flex-shrink: 0;
  height: 24px;
  padding: 0 9px;
  font-size: 11.5px;
  font-weight: 500;
  border-color: rgba(229, 72, 77, 0.45);
  background: var(--card);
  color: var(--red-text);
}
.anti-risk-banner-btn:hover {
  background: var(--red);
  border-color: var(--red);
  color: #ffffff;
}
.anti-risk-banner.sev-warn .anti-risk-banner-btn {
  border-color: rgba(255, 178, 36, 0.55);
  color: var(--amber-text);
}
.anti-risk-banner.sev-warn .anti-risk-banner-btn:hover {
  background: var(--amber);
  border-color: var(--amber);
  color: #111318;
}
/* Interactive High-Risk Desktop App Anti-Ban Guard Card */
.antiban-guard-card {
  flex-shrink: 0;
  border-radius: var(--radius);
  border: 1px solid rgba(229, 72, 77, 0.42);
  background: var(--red-soft);
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
}
.antiban-guard-card.sev-warn {
  border-color: rgba(255, 178, 36, 0.48);
  background: var(--amber-soft);
}
.antiban-guard-card.hidden { display: none; }
.antiban-guard-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}
.antiban-guard-title-wrap {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.antiban-guard-title {
  font-size: var(--text-action);
  font-weight: 600;
  color: var(--red-text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.antiban-guard-card.sev-warn .antiban-guard-title {
  color: var(--amber-text);
}
.antiban-guard-apps {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
  font-size: var(--text-badge);
  color: var(--text-2);
  min-width: 0;
}
.antiban-guard-apps .pill {
  height: 20px;
  padding: 0 7px;
  font-size: 11px;
  background: var(--card);
}
.antiban-guard-reasons {
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: var(--text-body);
  color: var(--text);
  line-height: 1.4;
  word-break: break-word;
}
.antiban-guard-reason-line {
  display: block;
}
.antiban-guard-guidance {
  font-size: var(--text-badge);
  color: var(--text-2);
  line-height: 1.4;
  word-break: break-word;
}
.antiban-guard-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 2px;
}
.antiban-guard-actions .btn {
  flex-shrink: 0;
}
.antiban-guard-card .msg-hint:empty {
  display: none;
}
.risk-drawer {
  z-index: 32;
}
.risk-drawer-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overflow-x: hidden;
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  scrollbar-width: thin;
}
.anti-risk-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.anti-risk-item {
  background: var(--card-alt);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  padding: 7px 9px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.anti-risk-item-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.anti-risk-item-title-wrap {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.anti-risk-item-title {
  font-size: var(--text-action);
  font-weight: 500;
  color: var(--text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.anti-risk-desc {
  font-size: var(--text-body);
  line-height: 1.42;
  color: var(--text-2);
}
.anti-risk-guidance {
  font-size: var(--text-badge);
  line-height: 1.4;
  color: var(--muted);
}
.anti-risk-apps {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px;
  font-size: var(--text-badge);
  color: var(--muted);
}
.anti-risk-apps .pill {
  height: 19px;
  padding: 0 6px;
  font-size: var(--text-badge);
}
.anti-risk-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px;
  padding-top: 2px;
}
.local-guide-tip {
  font-size: var(--text-body);
  line-height: 1.45;
  color: var(--muted);
  margin-bottom: 6px;
}
.local-guide-tip.warn { color: var(--amber-text); }
.local-guide-tip.err { color: var(--red-text); }
/* 5-Pill Local Status Matrix */
.status-pills-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.status-pill {
  cursor: pointer;
  font-family: var(--font-sans);
  border-color: var(--border);
  background: var(--card);
  color: var(--text-2);
  transition: border-color 0.15s, background 0.15s, color 0.15s;
}
.status-pill:hover {
  border-color: var(--primary);
}
.status-pill.selected {
  border-color: var(--primary);
  box-shadow: 0 0 0 2px var(--primary-soft);
}
.status-pill.ok {
  background: var(--green-soft);
  color: var(--green-text);
  border-color: rgba(48, 164, 108, 0.25);
}
.status-pill.warn {
  background: var(--amber-soft);
  color: var(--amber-text);
  border-color: rgba(255, 178, 36, 0.35);
}
.status-pill.err {
  background: var(--red-soft);
  color: var(--red-text);
  border-color: rgba(229, 72, 77, 0.35);
}
.status-dot {
  width: 6px;
  height: 6px;
  border-radius: 999px;
  background: var(--muted);
  flex-shrink: 0;
}
.status-pill.ok .status-dot { background: var(--green); }
.status-pill.warn .status-dot { background: var(--amber); }
.status-pill.err .status-dot { background: var(--red); }
.pill-action-bar {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  background: var(--card);
  border: 1px solid var(--border);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.pill-action-text {
  font-size: var(--text-body);
  line-height: 1.45;
  color: var(--text-2);
}
.pill-action-btns {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.quick-actions-row {
  margin-top: 8px;
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 8px;
}
.joint-diag-export-row {
  margin-top: 6px;
}
.btn-joint-export {
  width: 100%;
  justify-content: center;
}
.doctor-result-box {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  background: var(--card);
  border: 1px solid var(--border);
  font-size: var(--text-body);
  line-height: 1.45;
  color: var(--text-2);
}
.doctor-result-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  margin-bottom: 4px;
}
.doctor-issue-list {
  margin: 4px 0 0;
  padding-left: 16px;
  color: var(--text-2);
}
.doctor-issue-list li {
  margin: 2px 0;
}
/* Existing Router / Pair / List Elements */
#popoverRouterCard.is-calm-compact {
  padding: 9px 12px;
}
#popoverRouterCard.is-calm-compact .router-card-head,
#popoverRouterCard.is-calm-compact .router-line,
#popoverRouterCard.is-calm-compact #savedRoutersList {
  display: none;
}
.router-calm-row {
  display: none;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}
#popoverRouterCard.is-calm-compact .router-calm-row {
  display: flex;
}
.router-calm-left {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  flex: 1;
}
.router-calm-name {
  font-size: var(--text-action);
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.router-calm-pill {
  flex-shrink: 0;
}
.router-line {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.router-name {
  font-size: var(--text-title);
  font-weight: 600;
  color: var(--text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.router-sub {
  font-size: var(--text-body);
  line-height: 1.45;
  color: var(--muted);
  margin-top: 2px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.guardian-summary-row {
  margin-top: 4px;
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.guardian-summary-row.hidden {
  display: none;
}
.guardian-summary-text {
  font-size: var(--text-xs);
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
  flex: 1;
}
.pair-box {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px dashed var(--border);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.pair-box.hidden { display: none; }
.tunnel-pair-box {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: var(--radius);
  border: 1px solid rgba(255, 178, 36, 0.34);
  background: var(--amber-soft);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.tunnel-pair-box.hidden { display: none; }
.tunnel-pair-tip {
  font-size: var(--text-badge);
  line-height: 1.45;
  color: var(--amber-text);
}
.input-row {
  display: flex;
  gap: 6px;
}
input[type="text"] {
  flex: 1;
  min-width: 0;
  height: var(--h-btn);
  padding: 0 10px;
  border: 1px solid var(--border-strong);
  border-radius: var(--radius-md);
  background: var(--input-bg);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: var(--text-action);
  outline: none;
  transition: border-color 0.15s, box-shadow 0.15s;
}
#pairRouterIpInput,
#pairCodeInput,
#tunnelPairCodeInput {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
}
input[type="text"]::placeholder {
  color: var(--muted);
  font-family: var(--font-sans);
}
input[type="text"]:focus {
  border-color: var(--primary);
  box-shadow: 0 0 0 3px var(--primary-soft);
}
.discover-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-bottom: 8px;
}
.discover-label {
  font-size: var(--text-badge);
  color: var(--muted);
  white-space: nowrap;
}
.discover-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 22px;
  padding: 0 8px;
  border-radius: 999px;
  border: 1px solid var(--border-strong);
  background: var(--primary-soft);
  color: var(--primary);
  font-family: var(--font-mono);
  font-size: var(--text-badge);
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  transition: background 0.15s, border-color 0.15s;
}
.discover-pill:hover {
  border-color: var(--primary);
  background: var(--btn-hover);
}
/* Buttons (34px standard height, crisp solid Cairn family controls) */
.btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: var(--h-btn);
  padding: 0 12px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border-strong);
  background: var(--btn-sec-bg);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: var(--text-action);
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  box-shadow: none;
  transition: background 0.15s ease, border-color 0.15s ease, color 0.15s ease, transform 0.08s ease;
}
.btn:hover:not(:disabled) { background: var(--btn-hover); border-color: var(--border-strong); }
.btn:active:not(:disabled) { transform: translateY(0.5px); }
.btn:disabled { opacity: 0.55; cursor: not-allowed; }
.btn-sm { height: 28px; padding: 0 10px; font-size: var(--text-body); border-radius: var(--radius-md); }
.btn-xs { height: 25px; padding: 0 9px; font-size: var(--text-badge); border-radius: var(--radius-md); white-space: nowrap; flex-shrink: 0; }
.btn-primary {
  background: var(--primary-btn);
  border-color: var(--primary-btn);
  color: #ffffff;
  box-shadow: none;
}
.btn-primary:hover:not(:disabled) {
  background: var(--primary-hover);
  border-color: var(--primary-hover);
}
.btn-warn {
  background: #d97706;
  border-color: #d97706;
  color: #ffffff;
}
.btn-warn:hover:not(:disabled) { background: #b45309; border-color: #b45309; }
/* Toggles */
.toggle-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 0;
}
.toggle-row:first-child {
  padding-top: 2px;
}
.toggle-row:last-child {
  padding-bottom: 2px;
}
.toggle-row + .toggle-row {
  border-top: 1px solid var(--divider);
}
.toggle-label {
  font-size: var(--text-action);
  font-weight: 500;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.toggle-desc {
  font-size: var(--text-body);
  line-height: 1.48;
  color: var(--muted);
  margin-top: 3px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.switch {
  position: relative;
  display: inline-block;
  width: 38px;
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
  box-shadow: inset 0 1px 2px rgba(0, 0, 0, 0.14);
  transition: background 0.2s cubic-bezier(0.22, 1, 0.36, 1);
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
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.28), 0 0 1px rgba(0, 0, 0, 0.12);
  transition: transform 0.2s cubic-bezier(0.22, 1, 0.36, 1);
}
.switch input:checked + .slider { background: var(--primary); }
.switch input:checked + .slider:before { transform: translateX(16px); }
.switch input:focus-visible + .slider {
  outline: 2px solid var(--primary);
  outline-offset: 2px;
  box-shadow: 0 0 0 3px var(--primary-soft);
}
.msg-hint {
  font-size: var(--text-body);
  line-height: 1.45;
  color: var(--muted);
  margin-top: 4px;
  min-height: 16px;
}
.msg-hint:empty {
  display: none;
  margin-top: 0;
  min-height: 0;
}
.msg-hint.ok { color: var(--green-text); }
.msg-hint.warn { color: var(--amber-text); }
.msg-hint.err { color: var(--red-text); }
.status-sep {
  color: var(--border-strong);
  font-size: 12px;
  flex-shrink: 0;
}
.roaming-status-line {
  font-size: var(--text-meta);
  color: var(--text-2);
  margin-bottom: 6px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.roaming-upgrade-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 8px;
  margin-bottom: 6px;
  padding: 6px 8px;
  border-radius: var(--radius-md);
  background: var(--card-alt);
  border: 1px solid var(--border);
  min-width: 0;
}
.roaming-upgrade-bar.hidden { display: none; }
.roaming-upgrade-tip {
  font-size: var(--text-badge);
  color: var(--text-2);
  min-width: 0;
  flex: 1 1 160px;
  line-height: 1.35;
}
.roaming-upgrade-bar .btn-xs {
  white-space: nowrap;
  flex-shrink: 0;
}
.roaming-adv-drawer {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px dashed var(--border);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.roaming-adv-drawer.hidden { display: none; }
.roaming-adv-row {
  padding: 2px 0;
  border-top: none;
}
.rl-bound-wrap {
  margin-top: 6px;
  padding-top: 6px;
  border-top: 1px solid var(--border);
}
.rl-pair-toggle-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.footer-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}
.hidden { display: none !important; }
.repair-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 8px;
  padding: 6px 10px;
  border-radius: var(--radius-md);
  background: var(--amber-soft);
  border: 1px solid rgba(255, 178, 36, 0.45);
  font-size: var(--text-body);
  color: var(--amber-text);
}
.roaming-svc-row {
  margin-top: 6px;
  padding-top: 8px;
  border-top: 1px dashed var(--border);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}
.roaming-svc-left {
  display: flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  font-size: var(--text-action);
  font-weight: 500;
  color: var(--text);
  overflow: hidden;
}
.roaming-svc-left .rl-meta {
  font-size: 11.5px;
}
.roaming-svc-left .pill {
  font-size: 11px;
  padding: 1px 6px;
}
.roaming-svc-label {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-2);
  white-space: nowrap;
  flex-shrink: 0;
}
.repair-bar-text {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
/* Compact Lists (single outer .popover-body scroll only, zero nested scrollbars) */
.compact-list {
  margin-top: 6px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  overflow: visible;
}
.compact-row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 7px 10px;
  border-radius: 8px;
  background: var(--card);
  border: 1px solid var(--border);
  min-width: 0;
  white-space: nowrap;
  transition: border-color 0.15s ease, background 0.15s ease;
}
.compact-row.active {
  border-color: rgba(37, 99, 235, 0.42);
  background: var(--primary-soft);
}
.row-dot {
  width: 6px;
  height: 6px;
  border-radius: 999px;
  background: var(--border-strong);
  flex-shrink: 0;
}
.row-dot.on { background: var(--green); }
.row-dot.warn { background: var(--amber); }
.row-dot.err { background: var(--red); }
.row-status {
  font-size: var(--text-badge);
  color: var(--muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.row-status.warn { color: var(--amber-text); }
.row-name {
  flex: 1;
  min-width: 0;
  font-size: var(--text-action);
  font-weight: 500;
  color: var(--text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.row-ip {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
  font-size: var(--text-badge);
  color: var(--muted);
  background: var(--card-alt);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  padding: 1px 6px;
  cursor: pointer;
  flex-shrink: 0;
  transition: color 0.15s, border-color 0.15s;
}
.row-ip:hover { color: var(--primary); border-color: var(--primary); }
.row-actions {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}
.synergy-select {
  height: 24px;
  max-width: 112px;
  padding: 0 6px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: var(--card-alt);
  color: var(--text);
  font-size: var(--text-badge);
  font-weight: 500;
  outline: none;
}
.collapse-toggle {
  margin-top: 6px;
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 4px 8px;
  border: none;
  border-radius: var(--radius-md);
  background: transparent;
  color: var(--muted);
  font-family: var(--font-sans);
  font-size: var(--text-body);
  cursor: pointer;
  white-space: nowrap;
}
.collapse-toggle:hover {
  background: rgba(113, 113, 122, 0.14);
  color: var(--text);
}
/* Sticky Bottom Footer & Theme Segmented Control */
.popover-footer {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 9px 14px;
  border-top: 1px solid var(--border);
  background: var(--topbar-bg);
  font-size: var(--text-body);
  color: var(--muted);
  white-space: nowrap;
}
.footer-left {
  display: flex;
  align-items: center;
  min-width: 0;
}
.footer-right {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}
.brand-ver {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
  font-size: var(--text-badge);
  color: var(--muted);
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
  font-size: var(--text-body);
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
}
.footer-link:hover { color: var(--primary-hover); text-decoration: underline; }
/* Remote LAN controls */
.rl-mode-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid var(--border);
}
.rl-mode-label {
  font-size: var(--text-body);
  font-weight: 500;
  color: var(--muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.seg-group {
  display: inline-flex;
  background: var(--seg-bg);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  padding: 2px;
  gap: 2px;
  min-width: 0;
}
.seg-btn {
  border: none;
  background: transparent;
  color: var(--muted);
  font-family: var(--font-sans);
  font-size: var(--text-body);
  font-weight: 500;
  padding: 4px 8px;
  border-radius: 4px;
  cursor: pointer;
  white-space: nowrap;
  transition: background 0.15s, color 0.15s;
}
.seg-btn.active {
  background: var(--tab-active-bg);
  color: var(--text);
}
html[data-theme-pref="system"] .seg-btn[data-theme-choice="system"],
html[data-theme-pref="light"] .seg-btn[data-theme-choice="light"],
html[data-theme-pref="dark"] .seg-btn[data-theme-choice="dark"] {
  background: var(--tab-active-bg);
  color: var(--text);
}
.seg-btn:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.rl-quick-wrap {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid var(--border);
}
.rl-quick-title {
  font-size: var(--text-body);
  font-weight: 500;
  color: var(--muted);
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
  height: 28px;
  padding: 0 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border-strong);
  background: var(--card);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: var(--text-body);
  font-weight: 500;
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
  font-size: var(--text-badge);
  font-weight: 500;
  text-transform: uppercase;
  color: var(--muted);
  background: var(--card-alt);
  border-radius: 4px;
  padding: 0 4px;
  flex-shrink: 0;
}
.rl-foot-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px dashed var(--border);
  white-space: nowrap;
}
.rl-meta {
  font-size: var(--text-badge);
  font-variant-numeric: tabular-nums;
  color: var(--muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.rl-meta.ok { color: var(--green-text); }
.rl-meta.warn { color: var(--amber-text); }
.rl-meta.err { color: var(--red-text); }
.btn-icon-del {
  width: 22px;
  height: 22px;
  padding: 0;
  border-radius: var(--radius-md);
  border: 1px solid transparent;
  background: transparent;
  color: var(--muted);
  font-size: 13px;
  line-height: 1;
  cursor: pointer;
  flex-shrink: 0;
}
.btn-icon-del:hover {
  color: var(--red-text);
  background: var(--red-soft);
  border-color: rgba(229, 72, 77, 0.35);
}
/* P1-3: Full-Chain Diagnostics Action Bar */
.doctor-actions-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px dashed var(--border);
}
.diag-code-badge {
  font-family: var(--font-mono);
  font-size: var(--text-badge);
  font-weight: 500;
  padding: 2px 6px;
  border-radius: var(--radius-md);
  background: var(--primary-soft);
  color: var(--primary);
}
/* P1-2: Compact In-Shell AI Assistant Drawer (Zero-CLS) */
.ai-drawer {
  position: absolute;
  inset: 0;
  z-index: 30;
  background: var(--card);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.ai-drawer.hidden { display: none; }
.ai-drawer-head {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--border);
  background: var(--topbar-bg);
}
.ai-drawer-title-row {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.ai-stage-bar {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 14px;
  background: var(--card-alt);
  border-bottom: 1px solid var(--border);
  font-size: var(--text-body);
  color: var(--text-2);
}
.ai-stage-bar.hidden { display: none; }
.ai-messages {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overflow-x: hidden;
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  scrollbar-width: thin;
}
.ai-empty {
  margin: auto 0;
  padding: 16px 12px;
  text-align: center;
  border: 1px dashed var(--border-strong);
  border-radius: var(--radius);
  background: var(--card-alt);
}
.ai-empty-title {
  font-size: var(--text-title);
  font-weight: 600;
  color: var(--text);
  margin-bottom: 4px;
}
.ai-msg {
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-width: 94%;
}
.ai-msg.user {
  align-self: flex-end;
  align-items: flex-end;
}
.ai-msg.assistant {
  align-self: flex-start;
  align-items: flex-start;
  width: 100%;
  max-width: 100%;
}
.ai-bubble {
  padding: 8px 10px;
  border-radius: var(--radius);
  font-size: var(--text-body);
  line-height: 1.5;
  word-break: break-word;
  border: 1px solid var(--border);
}
.ai-msg.user .ai-bubble {
  background: var(--primary-soft);
  border-color: rgba(37, 99, 235, 0.25);
  color: var(--text);
}
.ai-msg.assistant .ai-bubble {
  background: var(--card-alt);
  color: var(--text);
  width: 100%;
}
.ai-bubble p { margin: 0 0 6px 0; }
.ai-bubble p:last-child { margin-bottom: 0; }
.ai-bubble ul { margin: 4px 0; padding-left: 18px; }
.ai-bubble li { margin: 2px 0; }
.ai-bubble code {
  font-family: var(--font-mono);
  font-size: var(--text-badge);
  padding: 1px 4px;
  border-radius: 4px;
  background: var(--pill-bg);
  color: var(--text);
}
.ai-bubble pre {
  margin: 6px 0;
  padding: 8px;
  border-radius: var(--radius-md);
  background: var(--input-bg);
  border: 1px solid var(--border);
  overflow-x: auto;
  font-family: var(--font-mono);
  font-size: var(--text-badge);
  line-height: 1.4;
}
.ai-bubble a {
  color: var(--primary);
  text-decoration: underline;
}
.ai-msg-thumbs {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  margin-top: 4px;
}
.ai-msg-thumb {
  width: 48px;
  height: 36px;
  object-fit: cover;
  border-radius: 4px;
  border: 1px solid var(--border);
}
.ai-receipt-card {
  width: 100%;
  margin-top: 6px;
  padding: 8px 10px;
  border-radius: var(--radius);
  border: 1px solid var(--border-strong);
  background: var(--card);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.ai-receipt-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.ai-receipt-path {
  font-size: var(--text-body);
  font-weight: 500;
  color: var(--text);
}
.ai-receipt-diff {
  font-family: var(--font-mono);
  font-size: var(--text-badge);
  padding: 4px 6px;
  border-radius: var(--radius-md);
  background: var(--card-alt);
  color: var(--text-2);
  word-break: break-all;
}
.ai-receipt-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.ai-error-meta {
  width: 100%;
  margin-top: 6px;
  padding: 7px 9px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(255, 178, 36, 0.36);
  background: var(--amber-soft);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.ai-error-source-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  flex-wrap: wrap;
}
.ai-error-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.ai-error-readonly-tip {
  font-size: var(--text-badge);
  color: var(--text-2);
  line-height: 1.4;
}
.ai-engine-cooldown-note {
  margin-top: 4px;
  padding: 6px 8px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(255, 178, 36, 0.34);
  background: var(--amber-soft);
  font-size: var(--text-badge);
  color: var(--amber-text);
  line-height: 1.4;
}
.ai-attach-strip {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 14px;
  border-top: 1px solid var(--border);
  background: var(--card-alt);
  overflow-x: auto;
}
.ai-attach-strip.hidden { display: none; }
.ai-attach-item {
  position: relative;
  flex-shrink: 0;
  width: 56px;
  height: 42px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border-strong);
  overflow: hidden;
  background: var(--input-bg);
}
.ai-attach-item img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}
.ai-attach-tag {
  position: absolute;
  left: 2px;
  bottom: 2px;
  font-size: 9px;
  padding: 0 3px;
  border-radius: 3px;
  background: rgba(15, 23, 42, 0.78);
  color: #fff;
}
.ai-attach-rm {
  position: absolute;
  top: 1px;
  right: 1px;
  width: 16px;
  height: 16px;
  border: none;
  border-radius: 999px;
  background: rgba(15, 23, 42, 0.78);
  color: #fff;
  font-size: 11px;
  line-height: 1;
  cursor: pointer;
  padding: 0;
}
.ai-composer {
  flex-shrink: 0;
  padding: 8px 14px 10px;
  border-top: 1px solid var(--border);
  background: var(--topbar-bg);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.ai-composer.dragover {
  outline: 2px dashed var(--primary);
  outline-offset: -3px;
}
.ai-composer-tools {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.ai-input-row {
  display: flex;
  align-items: flex-end;
  gap: 6px;
}
.ai-textarea {
  flex: 1;
  min-height: 36px;
  max-height: 92px;
  resize: none;
  padding: 7px 9px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border-strong);
  background: var(--input-bg);
  color: var(--text);
  font-family: var(--font-sans);
  font-size: var(--text-body);
  line-height: 1.4;
}
.ai-textarea:focus {
  outline: none;
  border-color: var(--primary);
}
.ai-send-btn {
  height: var(--h-btn);
  padding: 0 12px;
  flex-shrink: 0;
}
/* v1.3.4 Context-Aware Away AI Prompt Card (Gentle Blue/Amber, Zero Error Red) */
.away-ai-card {
  background: var(--primary-soft);
  border: 1px solid rgba(37, 99, 235, 0.32);
  border-radius: var(--radius);
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.away-ai-card.hidden { display: none; }
.away-ai-head {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.away-ai-title {
  font-size: var(--text-action);
  font-weight: 500;
  color: var(--text);
  line-height: 1.35;
}
.away-ai-desc {
  font-size: var(--text-body);
  color: var(--text-2);
  line-height: 1.45;
}
.away-ai-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 2px;
}
.connect-cta-row {
  margin-top: 10px;
}
.connect-cta-row.hidden { display: none; }
.connect-cta-btn {
  width: 100%;
  height: var(--h-btn);
  font-weight: 500;
}
.roaming-collapse-link {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 100%;
  padding: 7px 10px;
  border: 1px dashed var(--border);
  border-radius: var(--radius);
  background: transparent;
  color: var(--muted);
  font-family: var(--font-sans);
  font-size: var(--text-body);
  cursor: pointer;
  transition: color 0.15s, border-color 0.15s, background 0.15s;
}
.roaming-collapse-link:hover {
  color: var(--primary);
  border-color: var(--border-strong);
  background: var(--card-alt);
}
.roaming-collapse-link.is-disabled,
.roaming-collapse-link:disabled {
  opacity: 0.62;
  cursor: not-allowed;
  color: var(--muted);
  border-color: var(--border);
  background: transparent;
}
.roaming-collapse-link.hidden { display: none; }
/* v1.3.6 Restrained 2-tier Roaming Service Row (restrained palette, zero truncation) */
.roaming-svc-block {
  flex-direction: column;
  align-items: stretch;
  gap: 6px;
}
.roaming-svc-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.roaming-svc-desc {
  white-space: normal;
  overflow: visible;
  text-overflow: clip;
  line-height: 1.45;
  color: var(--muted);
}
.roaming-svc-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  padding-top: 2px;
}
.btn-subtle-danger {
  background: transparent;
  border-color: var(--border);
  color: var(--muted);
}
.btn-subtle-danger:hover:not(:disabled) {
  background: var(--red-soft);
  border-color: rgba(229, 72, 77, 0.42);
  color: var(--red-text);
}
/* v1.3.6 Global Shell-Level Update Feedback Bar */
.global-update-bar {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 14px;
  border-top: 1px solid var(--border);
  background: var(--card-alt);
  font-size: var(--text-body);
  color: var(--text-2);
}
.global-update-bar.hidden { display: none; }
.global-update-bar.is-available {
  background: var(--primary-soft);
  border-top-color: rgba(37, 99, 235, 0.28);
}
.global-update-bar.is-ok {
  background: var(--green-soft);
  border-top-color: rgba(48, 164, 108, 0.28);
}
.global-update-bar.is-err {
  background: var(--red-soft);
  border-top-color: rgba(229, 72, 77, 0.30);
}
.global-update-left {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.global-update-text {
  font-size: var(--text-body);
  font-weight: 500;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.global-update-bar.is-ok .global-update-text { color: var(--green-text); }
.global-update-bar.is-err .global-update-text { color: var(--red-text); }
.global-update-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}
.global-update-close {
  width: 22px;
  height: 22px;
  font-size: 14px;
  line-height: 1;
  border-color: transparent;
  background: transparent;
  color: var(--muted);
}
.global-update-close:hover {
  background: rgba(113, 113, 122, 0.18);
  border-color: transparent;
  color: var(--text);
}
.roaming-whitebox-bar {
  margin-top: 6px;
  padding: 6px 8px;
  border-radius: var(--radius-md);
  background: var(--card-alt);
  border: 1px solid var(--border);
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.roaming-wb-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}
.roaming-wb-key {
  font-size: var(--text-badge);
  color: var(--muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.roaming-wb-val {
  font-size: var(--text-badge);
  color: var(--text-2);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
  flex: 1;
  text-align: right;
}
.roaming-block-logs {
  margin-top: 6px;
  padding: 6px 8px;
  border-radius: var(--radius-md);
  background: var(--red-soft);
  border: 1px solid rgba(229, 72, 77, 0.25);
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.roaming-block-logs.hidden { display: none; }
.roaming-block-list {
  display: flex;
  flex-direction: column;
  gap: 3px;
  max-height: 112px;
  overflow-y: auto;
}
.roaming-block-item {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: var(--text-badge);
  color: var(--text-2);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.roaming-block-time {
  font-family: var(--font-mono);
  color: var(--muted);
  flex-shrink: 0;
}
.roaming-block-target {
  font-weight: 500;
  color: var(--red-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.roaming-block-reason {
  color: var(--muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
  flex: 1;
}
/* P2-2A: Multi-Router Smart Probe Bar */
.saved-routers-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 2px 0 4px;
}
.saved-routers-label {
  font-size: var(--text-badge);
  font-weight: 500;
  color: var(--muted);
  white-space: nowrap;
}
.saved-routers-actions {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-shrink: 0;
}
.router-probe-pill {
  height: 20px;
  padding: 0 6px;
  font-size: 11px;
  font-weight: 500;
}
/* P1-4: Local Offline QR Pairing Bar */
.pair-qr-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  margin-bottom: 6px;
}
.pair-qr-actions {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-shrink: 0;
}
.pair-qr-tip {
  font-size: var(--text-badge);
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
/* P2-3: Team Allowed Services Read-Only Header */
.rl-quick-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  margin-bottom: 6px;
  min-width: 0;
}
.rl-quick-head-left {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.rl-quick-head .rl-quick-title {
  margin-bottom: 0;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.rl-allow-pill {
  height: 20px;
  padding: 0 6px;
  font-size: 11px;
  font-weight: 500;
}
.rl-allow-admin-link {
  font-size: var(--text-badge);
  white-space: nowrap;
  flex-shrink: 0;
}
/* P2-2B: Admin Offline Plugin Push */
.plugin-push-block {
  flex-direction: column;
  align-items: stretch;
  gap: 6px;
}
.plugin-push-block.hidden { display: none; }
.plugin-push-dropzone {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 7px 9px;
  border-radius: var(--radius-md);
  border: 1px dashed var(--border-strong);
  background: var(--input-bg);
  transition: border-color 0.15s ease, background 0.15s ease;
  min-width: 0;
}
.plugin-push-dropzone.dragover {
  border-color: var(--primary);
  background: var(--primary-soft);
}
.plugin-push-file {
  font-size: var(--text-badge);
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
  flex: 1;
}
.expires-pill {
  font-size: 11px;
  padding: 1px 6px;
  background: var(--amber-soft);
  color: var(--amber-text);
  border-color: rgba(245, 158, 11, 0.35);
}
.connect-cta-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.connect-cta-secondary-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.connect-cairn-btn {
  flex-shrink: 0;
  white-space: nowrap;
}
.connect-fallback-link {
  align-self: center;
  font-size: 11.5px;
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
#popoverRouterCard {
  position: relative;
}
#popoverRouterCard.cairn-drop-active {
  border-color: var(--primary);
  box-shadow: 0 0 0 2px var(--primary-soft);
}
.cairn-drop-overlay {
  position: absolute;
  inset: 0;
  border: 1.5px dashed var(--primary);
  border-radius: var(--radius-lg);
  background: var(--primary-soft);
  backdrop-filter: blur(2px);
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--primary);
  pointer-events: none;
  z-index: 6;
}
.cairn-drop-overlay.hidden {
  display: none;
}
.router-sub.is-err {
  color: var(--err);
}
.pair-hint-row {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
}
.pair-hint-row .msg-hint {
  flex: 1;
  min-width: 0;
  margin-top: 0;
}
.pair-hint-cairn-btn {
  flex-shrink: 0;
  font-size: 11.5px;
  color: var(--primary);
  white-space: nowrap;
  padding-top: 1px;
}
.pair-hint-cairn-btn.hidden {
  display: none;
}
.member-route-notice {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  background: var(--primary-soft);
  border: 1px solid rgba(37, 99, 235, 0.25);
  color: var(--text);
  font-size: var(--text-body);
}
.member-route-notice-text {
  min-width: 0;
  flex: 1;
  line-height: 1.4;
}
.lan-tools-subhead {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--muted);
  margin: 10px 0 4px;
}
.lan-tools-subhead:first-of-type {
  margin-top: 4px;
}
.lan-svc-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px;
}
.lan-svc-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 7px 9px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--input-bg);
  cursor: pointer;
  text-align: left;
  min-width: 0;
  transition: border-color 0.15s ease, background 0.15s ease;
}
.lan-svc-card:hover {
  border-color: var(--primary);
  background: var(--primary-soft);
}
.lan-svc-name {
  font-size: var(--text-body);
  font-weight: 500;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.lan-svc-proto {
  font-size: 10.5px;
  color: var(--muted);
  text-transform: uppercase;
  flex-shrink: 0;
}
.autofix-result-card {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--input-bg);
  font-size: var(--text-body);
}
/* Stage 1: Autopilot top card & AI Share Hub white-box card */
.autopilot-card {
  background: var(--card);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 10px 12px;
  box-shadow: var(--card-shadow);
}
.autopilot-summary-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 6px;
}
.autopilot-summary-text {
  font-size: var(--text-body);
  color: var(--text-2);
  line-height: 1.45;
  flex: 1;
  min-width: 0;
}
.autopilot-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
  max-width: 100%;
}
.autopilot-actions .btn-xs {
  white-space: nowrap;
  flex-shrink: 0;
}
.autopilot-result-box {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  font-size: var(--text-body);
  line-height: 1.45;
  color: var(--text-2);
}
.autopilot-result-diag {
  font-weight: 500;
  color: var(--text);
  margin-bottom: 4px;
}
.autopilot-step-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 3px 0;
  font-size: var(--text-badge);
}
.autopilot-step-title {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
  flex: 1;
}
.ai-hub-stats-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 6px;
  margin: 8px 0;
}
.ai-hub-stat-box {
  padding: 6px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  text-align: center;
  min-width: 0;
}
.ai-hub-stat-val {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.ai-hub-stat-lbl {
  font-size: 11px;
  color: var(--muted);
  margin-top: 2px;
}
.ai-hub-subhead {
  font-size: var(--text-badge);
  font-weight: 600;
  color: var(--muted);
  margin: 8px 0 4px;
}
.ai-hub-custom-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: 6px;
  padding: 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
}
.ai-hub-form-row {
  display: flex;
  gap: 6px;
  min-width: 0;
}
.ai-hub-form-row input,
.ai-hub-form-row select {
  flex: 1;
  min-width: 0;
  height: 30px;
  padding: 0 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--input-bg);
  color: var(--text);
  font-size: var(--text-badge);
  font-family: inherit;
}
.ai-hub-form-row select {
  flex: 0 0 86px;
}
/* Stage 2: Desktop Safety Guard & White-box Receipts */
.desktop-red-banner {
  border-color: rgba(229, 72, 77, 0.45);
  background: var(--red-soft);
}
.guard-subhead {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-size: var(--text-badge);
  font-weight: 600;
  color: var(--muted);
  margin: 10px 0 5px;
  min-width: 0;
}
.guard-quick-btns {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}
.guard-ws-input-row {
  margin-bottom: 6px;
}
.guard-ws-path {
  flex: 1;
  min-width: 0;
  font-family: var(--font-mono);
  font-size: var(--text-badge);
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.guard-approval-item,
.guard-receipt-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 7px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  min-width: 0;
}
.guard-approval-item {
  border-color: rgba(229, 72, 77, 0.35);
}
.guard-item-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}
.guard-item-title {
  flex: 1;
  min-width: 0;
  font-size: var(--text-body);
  font-weight: 500;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.guard-item-meta {
  font-size: 11px;
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.guard-item-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 6px;
  margin-top: 2px;
}
.guard-stat-inline {
  font-size: 11px;
  font-weight: 500;
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.guard-policy-box {
  padding: 6px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
}
.guard-toggle-row {
  padding: 5px 0;
}
.guard-limit-input-wrap {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  flex-shrink: 0;
}
.guard-num-input {
  width: 68px;
  height: 28px;
  padding: 0 6px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--input-bg);
  color: var(--text);
  font-size: var(--text-badge);
  font-family: var(--font-mono);
  text-align: right;
  flex-shrink: 0;
}
.guard-unit-suffix {
  font-size: var(--text-badge);
  color: var(--muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.guard-preset-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 4px 0 6px;
}
.guard-preset-lbl {
  font-size: var(--text-badge);
  color: var(--muted);
  white-space: nowrap;
}
.guard-preset-btns {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
}
.guard-preset-btn.is-active {
  background: var(--primary-soft);
  border-color: var(--primary);
  color: var(--primary);
  font-weight: 600;
}
.guard-save-row {
  display: flex;
  justify-content: flex-end;
  padding-top: 6px;
  margin-top: 4px;
  border-top: 1px dashed var(--border);
}
/* Stage 3: Unified Intent Entry, On-Demand Banners, Weekly Value Card & Roaming Settings */
.intent-quick-wrap {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-radius: var(--radius);
  border: 1px solid var(--border);
  background: var(--card);
  min-width: 0;
}
.intent-input-row {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.intent-input-row input[type="text"] {
  flex: 1;
  min-width: 0;
  height: 30px;
  padding: 0 9px;
  font-size: var(--text-body);
}
.intent-result-card {
  padding: 8px 9px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}
.intent-result-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}
.intent-result-badges {
  display: flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  overflow: hidden;
}
.intent-result-head-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}
.intent-close-btn {
  width: 22px;
  height: 22px;
  font-size: 14px;
  line-height: 1;
}
.intent-result-answer {
  font-size: var(--text-body);
  line-height: 1.5;
  color: var(--text);
  word-break: break-word;
  overflow-wrap: anywhere;
  white-space: pre-wrap;
  max-height: 160px;
  overflow-y: auto;
}
.intent-result-meta {
  font-size: 11px;
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.stage3-inline-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  border-radius: var(--radius);
  border: 1px solid rgba(217, 119, 6, 0.35);
  background: var(--amber-soft);
  min-width: 0;
}
.stage3-inline-banner.ext-trust-banner {
  border-color: rgba(37, 99, 235, 0.35);
  background: var(--primary-soft);
}
.stage3-banner-left {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.stage3-banner-text {
  font-size: var(--text-body);
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.stage3-banner-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}
.value-stats-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 6px;
  margin-top: 6px;
}
.value-stat-tile {
  padding: 6px 4px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  text-align: center;
  min-width: 0;
}
.value-stat-val {
  font-size: 13px;
  font-weight: 600;
  color: var(--text);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.value-stat-lbl {
  font-size: 10.5px;
  color: var(--muted);
  margin-top: 2px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.hotkey-input-row {
  margin-top: 4px;
  margin-bottom: 2px;
}
.hotkey-input-row input[type="text"] {
  height: 28px;
  font-family: var(--font-mono);
  font-size: var(--text-badge);
}
.roam-actions-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 4px;
}
.roam-actions-row .btn {
  flex: 1 1 0;
  min-width: 0;
  padding: 0 6px;
}
/* v1.9.5: Pin star button (LAN computers) + Compact collapsible cards */
.btn-pin-star {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  padding: 0;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--muted);
  font-size: 13px;
  line-height: 1;
  cursor: pointer;
  flex-shrink: 0;
  transition: color 0.15s, background 0.15s;
}
.btn-pin-star:hover {
  background: var(--btn-hover);
  color: var(--amber-text);
}
.btn-pin-star.is-pinned {
  color: var(--amber);
}
.lan-tools-opt-section.hidden {
  display: none;
}
.custom-api-toggle {
  margin-top: 4px;
}
.collapsible-card {
  padding: 0;
  overflow: hidden;
}
.collapsible-head {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 14px;
  border: none;
  background: transparent;
  color: var(--text);
  font-family: var(--font-sans);
  text-align: left;
  cursor: pointer;
  transition: background 0.15s;
}
.collapsible-head:hover {
  background: rgba(113, 113, 122, 0.08);
}
.collapsible-chevron {
  font-size: 12px;
  color: var(--muted);
  flex-shrink: 0;
  transition: transform 0.16s ease;
}
.collapsible-card:not(.is-collapsed) .collapsible-chevron {
  transform: rotate(90deg);
}
.collapsible-body {
  padding: 0 14px 12px;
  border-top: 1px solid var(--border);
  padding-top: 10px;
}
.collapsible-card.is-collapsed .collapsible-body {
  display: none;
}
.collapsible-toolbar {
  display: flex;
  justify-content: flex-end;
  margin-bottom: 6px;
}
</style>
</head>
`
