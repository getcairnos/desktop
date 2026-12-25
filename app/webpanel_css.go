package main

const panelHeadCSS = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>成蹊 CairnOS · AI 电脑助手</title>
<link id="brandFaviconLink" rel="icon" type="image/png" href="/favicon.png?v=cairn3">
<link rel="alternate icon" type="image/x-icon" href="/favicon.ico?v=cairn3">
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

  /* 4-tier typography scale (L1 Card Title 14px / L2 Body & Primary CTA 13px / L3 Secondary Btn & Live Logs 12px / L4 Pill & Micro-label 11.5px) */
  --text-l1: 14px;
  --text-l2: 13px;
  --text-l3: 12px;
  --text-l4: 11.5px;
  --text-title: var(--text-l1);
  --text-action: var(--text-l2);
  --text-body: var(--text-l2);
  --text-secondary: var(--text-l3);
  --text-badge: var(--text-l4);
  --h-pill: 22px;
  --h-btn: 34px;
  --radius-shell: 12px;
  --radius: 12px;
  --radius-lg: 8px;
  --radius-md: 6px;
  --radius-sm: 4px;

  /* Light theme tokens (1:1 aligned with Cairn Router WebUI app_tokens.css) */
  --bg: #f1f5f9;
  --topbar-bg: rgba(255, 255, 255, 0.96);
  --card: #ffffff;
  --card-alt: #f8fafc;
  --border: #e2e8f0;
  --border-strong: #cbd5e1;
  --divider: #e2e8f0;
  --card-highlight: none;
  --card-shadow: none;
  --text: #0f172b;
  --text-2: #2d384d;
  --text-sub: #2d384d;
  --muted: #526075;
  --primary: #2563eb;
  --primary-btn: #2563eb;
  --primary-btn-text: #ffffff;
  --primary-btn-hover: #1d4ed8;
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
  --log-bg: #f8fafc;
  --seg-bg: #f1f5f9;
  --tab-active-bg: #ffffff;
  --switch-bg: #cbd5e1;
  --pill-bg: rgba(15, 23, 43, 0.05);
  --pill-border: rgba(15, 23, 43, 0.10);
  --pill-text: #526075;
  --shadow: 0 10px 30px -6px rgba(9, 9, 11, 0.16), 0 4px 12px rgba(9, 9, 11, 0.08);
}
html[data-theme="dark"] {
  color-scheme: dark;
  --bg: #070708;
  --topbar-bg: rgba(13, 15, 20, 0.94);
  --card: #111318;
  --card-alt: #191d26;
  --border: #283042;
  --border-strong: #374158;
  --divider: #283042;
  --card-highlight: none;
  --card-shadow: none;
  --text: #ffffff;
  --text-2: #e2e8f0;
  --text-sub: #e2e8f0;
  --muted: #b4bed2;
  --primary: #4d8eff;
  --primary-btn: #2f71e3;
  --primary-btn-text: #ffffff;
  --primary-btn-hover: #2563eb;
  --primary-hover: #6fa6ff;
  --primary-soft: rgba(77, 142, 255, 0.17);
  --green: #30a46c;
  --green-text: #57c26c;
  --green-soft: rgba(48, 164, 108, 0.16);
  --amber: #ffb224;
  --amber-text: #ffc53d;
  --amber-soft: rgba(255, 178, 36, 0.16);
  --red: #e5484d;
  --red-text: #ff6369;
  --red-soft: rgba(229, 72, 77, 0.16);
  --btn-sec-bg: #27272a;
  --btn-hover: #3f3f46;
  --input-bg: #09090b;
  --log-bg: #111113;
  --seg-bg: #0d0f14;
  --tab-active-bg: #191d26;
  --switch-bg: #374158;
  --pill-bg: rgba(255, 255, 255, 0.06);
  --pill-border: rgba(255, 255, 255, 0.12);
  --pill-text: #e2e8f0;
  --shadow: 0 14px 36px -6px rgba(0, 0, 0, 0.56), 0 4px 12px rgba(0, 0, 0, 0.36);
}
@media (prefers-color-scheme: dark) {
  html:not([data-theme="light"]) {
    color-scheme: dark;
    --bg: #070708;
    --topbar-bg: rgba(13, 15, 20, 0.94);
    --card: #111318;
    --card-alt: #191d26;
    --border: #283042;
    --border-strong: #374158;
    --divider: #283042;
    --card-highlight: none;
    --card-shadow: none;
    --text: #ffffff;
    --text-2: #e2e8f0;
    --text-sub: #e2e8f0;
    --muted: #b4bed2;
    --primary: #4d8eff;
    --primary-btn: #2f71e3;
    --primary-btn-text: #ffffff;
    --primary-btn-hover: #2563eb;
    --primary-hover: #6fa6ff;
    --primary-soft: rgba(77, 142, 255, 0.17);
    --green: #30a46c;
    --green-text: #57c26c;
    --green-soft: rgba(48, 164, 108, 0.16);
    --amber: #ffb224;
    --amber-text: #ffc53d;
    --amber-soft: rgba(255, 178, 36, 0.16);
    --red: #e5484d;
    --red-text: #ff6369;
    --red-soft: rgba(229, 72, 77, 0.16);
    --btn-sec-bg: #27272a;
    --btn-hover: #3f3f46;
    --input-bg: #09090b;
    --log-bg: #111113;
    --seg-bg: #0d0f14;
    --tab-active-bg: #191d26;
    --switch-bg: #374158;
    --pill-bg: rgba(255, 255, 255, 0.06);
    --pill-border: rgba(255, 255, 255, 0.12);
    --pill-text: #e2e8f0;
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
.topbar-back-btn {
  width: 26px;
  height: 26px;
  min-width: 26px;
  flex-shrink: 0;
  font-size: 14px;
  font-weight: 700;
  line-height: 1;
  color: var(--text);
  border-radius: 6px;
  transition: background 0.16s ease, color 0.16s ease, opacity 0.16s ease;
}
.topbar-back-btn:disabled {
  opacity: 0.34;
  cursor: default;
  pointer-events: none;
}
.tab-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 3px;
  min-width: 0;
  height: 28px;
  padding: 0 4px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--muted);
  font-family: var(--font-sans);
  font-size: 14px;
  font-weight: 600;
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
  font-weight: 700;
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
.tab-dot {
  display: inline-block;
  width: 7px;
  height: 7px;
  margin-left: 4px;
  border-radius: 999px;
  background: var(--primary);
  box-shadow: 0 0 0 2px var(--primary-soft);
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
  font-size: var(--text-l1);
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
/* 5-Pill Local Status Matrix — strict single-row 5 columns in 436px compact window */
.status-pills-grid {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 4px;
}
.status-pill {
  cursor: pointer;
  font-family: var(--font-sans);
  font-size: 11px;
  height: 24px;
  padding: 0 3px;
  gap: 3px;
  justify-content: center;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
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
.overview-ops-fold {
  margin-top: 8px;
}
.overview-ops-fold .quick-actions-row {
  margin-top: 0;
}
.quick-actions-row {
  margin-top: 8px;
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 8px;
}
.joint-diag-export-row {
  margin-top: 6px;
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px;
}
.btn-joint-export {
  width: 100%;
  justify-content: center;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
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
#popoverRouterCard.is-calm-compact .connect-cta-row,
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
  font-size: var(--text-badge);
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
.btn-sm { height: 28px; padding: 0 10px; font-size: var(--text-l3); border-radius: var(--radius-md); }
.btn-xs { height: 25px; padding: 0 9px; font-size: var(--text-l3); border-radius: var(--radius-md); white-space: nowrap; flex-shrink: 0; }
.btn-primary {
  background: var(--primary-btn);
  border-color: var(--primary-btn);
  color: var(--primary-btn-text);
  box-shadow: none;
}
.btn-primary:hover:not(:disabled) {
  background: var(--primary-btn-hover);
  border-color: var(--primary-btn-hover);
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
  font-size: var(--text-badge);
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
#roamingGuardAlert .repair-bar-text {
  white-space: normal;
  overflow: visible;
  text-overflow: clip;
  line-height: 1.45;
  word-break: break-word;
}
.vault-dualnic-bar {
  margin-top: 6px;
  padding: 6px 9px;
  border-radius: var(--radius-md);
  background: var(--amber-soft);
  color: var(--text);
  font-size: 11.5px;
  line-height: 1.45;
}
.vault-dualnic-bar.hidden {
  display: none;
}
.onboard-cudy-pw-box {
  margin-bottom: 8px;
  padding: 7px 8px;
  border-radius: var(--radius-md);
  background: var(--card-alt);
  border: 1px solid var(--border);
}
.onboard-cudy-pw-label {
  font-size: 11px;
  color: var(--muted);
  margin-bottom: 5px;
}
.onboard-cudy-pw-row {
  display: flex;
  align-items: center;
  gap: 5px;
}
.onboard-cudy-pw-row input {
  flex: 1;
  min-width: 0;
  height: 26px;
  font-size: 11.5px;
  padding: 0 7px;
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
  border-radius: var(--radius);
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
  color: var(--red-text);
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
  padding: 0;
  border-radius: 0;
  border: none;
  background: transparent;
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
.intent-result-title {
  font-size: var(--text-action);
  font-weight: 600;
  color: var(--text);
  line-height: 1.35;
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
.intent-result-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.intent-result-suggestions {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding-top: 4px;
  border-top: 1px dashed var(--border);
}
.intent-suggestion-btn {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
  text-align: left;
  padding: 5px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card);
  color: var(--text);
  font-size: 12px;
  cursor: pointer;
  transition: border-color 0.15s, background 0.15s;
}
.intent-suggestion-btn:hover {
  border-color: var(--primary);
  background: var(--primary-soft);
}
.intent-suggestion-title {
  font-weight: 500;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
  flex: 1;
}
.intent-suggestion-tag {
  font-size: 11px;
  color: var(--muted);
  flex-shrink: 0;
}
.assistant-spotlight {
  box-shadow: 0 0 0 2px var(--primary), 0 0 0 5px var(--primary-soft) !important;
  transition: box-shadow 0.25s ease;
}
.intent-result-meta {
  font-size: 11px;
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.intent-result-feedback {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-top: 6px;
  margin-top: 2px;
  border-top: 1px dashed var(--border);
}
.intent-feedback-label {
  font-size: 11px;
  color: var(--muted);
  white-space: nowrap;
}
.intent-feedback-btns {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}
.zero-lines-cloud-card {
  border-color: var(--primary);
  background: var(--primary-soft);
}
.zero-lines-cloud-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}
.zero-lines-cloud-desc {
  font-size: 12px;
  color: var(--muted);
  line-height: 1.45;
  margin-top: 6px;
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
  line-height: 1.35;
  white-space: normal;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
  min-width: 0;
}
.onboard-copilot-banner {
  padding: 8px 10px;
  border-radius: var(--radius);
  border: 1px solid rgba(59, 130, 246, 0.42);
  background: var(--primary-soft);
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.onboard-copilot-banner.hidden {
  display: none;
}
.onboard-copilot-banner-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.onboard-copilot-head-left {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.onboard-copilot-title {
  font-size: 12px;
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.onboard-copilot-msg {
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--text);
  white-space: normal;
  word-break: break-word;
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
.onboard-quickstart-card {
  border-color: var(--border-strong);
  background: var(--card);
  padding: 12px 14px;
}
.onboard-quickstart-card.hidden {
  display: none;
}
/* ADR-070 Native 6-Step Automatic Onboarding Wizard (compact 436x640, zero horizontal scroll) */
.wizard-subtitle {
  font-size: 13px;
  line-height: 1.5;
  color: var(--muted);
  margin-top: 4px;
}
.wizard-progress-box {
  margin-top: 10px;
  padding: 12px 14px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card);
}
.wizard-progress-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 13.5px;
  line-height: 1.45;
}
.wizard-step-title {
  font-weight: 600;
  color: var(--text);
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.wizard-progress-pct {
  font-weight: 600;
  color: var(--primary);
  white-space: nowrap;
  flex-shrink: 0;
}
.wizard-bar-track {
  margin-top: 6px;
  width: 100%;
  height: 4px;
  border-radius: 999px;
  background: var(--border);
  overflow: hidden;
}
.wizard-bar-fill {
  height: 100%;
  border-radius: 999px;
  background: var(--primary);
  transition: width 0.25s ease;
}
.wizard-subtitle.hidden,
.wizard-progress-box.hidden,
.firewall-gentle-tip.hidden,
.wizard-rescue-drawer.hidden {
  display: none;
}
.wizard-rescue-drawer {
  margin-top: 8px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.wizard-rescue-toggle-btn {
  white-space: nowrap;
}
.wizard-done-cta {
  flex: 1;
  min-width: 0;
  min-height: 34px;
  font-size: 12.5px;
  font-weight: 600;
  justify-content: center;
}
.wizard-bar-fill.done {
  background: var(--green);
}
.wizard-bar-fill.warn {
  background: var(--amber);
}
.wizard-bar-fill.err {
  background: var(--red);
}
.wizard-status-msg {
  margin-top: 8px;
  font-size: 13px;
  line-height: 1.55;
  color: var(--text);
  word-break: break-word;
}
.wizard-error-detail {
  margin-top: 5px;
  padding: 5px 7px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(239, 68, 68, 0.35);
  background: rgba(239, 68, 68, 0.08);
  color: var(--red-text);
  font-size: 11px;
  line-height: 1.4;
  word-break: break-word;
}
.wizard-error-detail.hidden {
  display: none;
}
.wizard-risk-note {
  margin-top: 5px;
  font-size: 11px;
  line-height: 1.4;
  color: var(--muted);
}
.wizard-risk-note.hidden {
  display: none;
}
.wizard-action-box {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(245, 158, 11, 0.45);
  background: rgba(245, 158, 11, 0.1);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.wizard-action-box.is-success {
  border-color: rgba(48, 164, 108, 0.38);
  background: var(--green-soft);
}
.wizard-action-box.is-success .passcode-saved-box {
  margin-top: 4px;
  padding: 8px 0 0;
  border: none;
  border-top: 1px dashed var(--border);
  border-radius: 0;
  background: transparent;
}
.wizard-action-box.hidden {
  display: none;
}
.wizard-action-title {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text);
}
.wizard-action-desc {
  font-size: 13px;
  line-height: 1.55;
  color: var(--text);
  word-break: break-word;
}
#wizardWiFiInfoText {
  font-size: 13.5px;
  line-height: 1.6;
}
.wizard-action-desc code {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 11px;
  padding: 1px 4px;
  border-radius: 4px;
  background: var(--card);
  border: 1px solid var(--border);
}
.wizard-action-btns {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  align-items: center;
}
.wizard-action-btns .btn {
  text-decoration: none;
}
.wizard-pw-row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.wizard-pw-row.hidden {
  display: none;
}
.wizard-pw-row input {
  flex: 1;
  min-width: 0;
  font-size: 12px;
  padding: 5px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card);
  color: var(--text);
  box-sizing: border-box;
}
.wizard-main-actions {
  margin-top: 10px;
  display: flex;
  gap: 6px;
}
.wizard-primary-btn {
  flex: 1;
  min-width: 0;
  justify-content: center;
  padding: 10px 16px;
  min-height: 40px;
  font-size: var(--text-l2);
  font-weight: 600;
}
.wizard-primary-btn:not(.btn-primary) {
  min-height: 32px;
  padding: 6px 12px;
  font-size: var(--text-l3);
  font-weight: 500;
}
.wizard-log-fold {
  margin-top: 7px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--log-bg);
  overflow: hidden;
}
.wizard-log-fold.hidden {
  display: none;
}
.wizard-log-summary {
  list-style: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 6px 8px;
  font-size: var(--text-l3);
  color: var(--muted);
  cursor: pointer;
  user-select: none;
}
.wizard-log-summary::-webkit-details-marker {
  display: none;
}
.wizard-log-line {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.wizard-log-count {
  flex-shrink: 0;
  font-size: var(--text-l4);
  color: var(--muted);
}
.wizard-log-pre {
  margin: 0;
  padding: 8px 10px;
  border-top: 1px solid var(--border);
  font-family: var(--font-mono);
  font-size: var(--text-l3);
  line-height: 1.5;
  color: var(--text-2);
  max-height: 132px;
  overflow-y: auto;
  white-space: pre-wrap;
  word-break: break-word;
}
.onboard-wb-mode-tag {
  font-size: 11px;
  font-weight: 600;
  color: var(--muted);
}
.onboard-wb-summary {
  font-size: 12px;
  line-height: 1.45;
  color: var(--muted);
  margin-top: 2px;
}
.onboard-wb-checklist {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
  margin-top: 6px;
}
.onboard-wb-checklist.hidden {
  display: none;
}
.onboard-prompt-box {
  margin-top: 6px;
  padding: 6px 9px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
}
.onboard-prompt-box.hidden {
  display: none;
}
.onboard-prompt-label {
  font-size: 11px;
  color: var(--muted);
  margin-bottom: 2px;
}
.onboard-prompt-text {
  font-size: 12px;
  font-weight: 500;
  color: var(--text);
  line-height: 1.4;
  word-break: break-word;
  user-select: text;
}
.onboard-wb-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: 8px;
}
.onboard-primary-btn {
  order: -1;
  flex: 1 1 140px;
  min-width: 0;
}
.onboard-tools-footnote {
  margin-top: 6px;
  font-size: 11px;
  line-height: 1.4;
  color: var(--muted);
}
.onboard-tools-footnote.hidden {
  display: none;
}
/* 6-Stage Onboarding Baton, Offline Rescue & Stage 6 AI Env Audit (compact 436x640) */
.onboard-progress-strip {
  margin-top: 6px;
  padding: 6px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
}
.onboard-progress-strip.hidden {
  display: none;
}
.onboard-progress-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-size: 11px;
  line-height: 1.35;
}
.onboard-progress-title {
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
}
.onboard-progress-next {
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.onboard-step-dots {
  display: grid;
  grid-template-columns: repeat(6, minmax(0, 1fr));
  gap: 4px;
  margin-top: 6px;
}
.onboard-step-chip {
  font-size: 10px;
  line-height: 1.3;
  text-align: center;
  padding: 2px 3px;
  border-radius: 999px;
  border: 1px solid var(--border);
  color: var(--muted);
  background: var(--card);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.onboard-step-chip.done {
  border-color: rgba(16, 185, 129, 0.35);
  background: rgba(16, 185, 129, 0.12);
  color: var(--green-text);
  font-weight: 600;
}
.onboard-step-chip.active {
  border-color: rgba(59, 130, 246, 0.45);
  background: var(--primary-soft);
  color: var(--primary);
  font-weight: 600;
}
.onboard-handoff-bar {
  margin-top: 6px;
  padding: 7px 9px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(16, 185, 129, 0.4);
  background: rgba(16, 185, 129, 0.1);
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 8px;
}
.onboard-handoff-bar.hidden {
  display: none;
}
.onboard-handoff-text {
  font-size: 11px;
  font-weight: 600;
  line-height: 1.35;
  color: var(--text);
  flex: 1 1 180px;
  min-width: 0;
  white-space: normal;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.onboard-fold {
  margin-top: 8px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--card);
  overflow: hidden;
}
.ai-env-audit-fold {
  margin-top: 8px;
}
.onboard-fold-summary {
  list-style: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 7px 9px;
  font-size: 12px;
  font-weight: 500;
  color: var(--text);
  cursor: pointer;
  user-select: none;
}
.onboard-fold-summary::-webkit-details-marker {
  display: none;
}
.onboard-fold-summary::before {
  content: "▸";
  font-size: 10px;
  color: var(--muted);
  margin-right: 4px;
  transition: transform 0.15s ease;
}
.onboard-fold[open] > .onboard-fold-summary::before {
  transform: rotate(90deg);
}
.onboard-fold-summary > span:first-child {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.onboard-fold-body {
  padding: 8px 9px 9px;
  border-top: 1px solid var(--border);
  display: flex;
  flex-direction: column;
  gap: 7px;
}
.onboard-rescue-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  flex-wrap: wrap;
}
.onboard-backup-chip,
.onboard-progress-mini {
  font-size: 11px;
  color: var(--muted);
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.onboard-backup-chip.hidden,
.onboard-progress-mini.hidden {
  display: none;
}
.onboard-probe-box {
  padding: 7px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  font-size: 11px;
  line-height: 1.45;
}
.onboard-probe-box.hidden {
  display: none;
}
.onboard-probe-headline {
  font-weight: 600;
  color: var(--text);
}
.onboard-probe-detail {
  margin-top: 2px;
  color: var(--muted);
  word-break: break-word;
}
.onboard-probe-routers {
  margin-top: 5px;
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.onboard-probe-routers.hidden {
  display: none;
}
.onboard-static-box {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.onboard-static-grid {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
  gap: 6px;
}
.onboard-static-grid select,
.onboard-static-custom input {
  width: 100%;
  min-width: 0;
  font-size: 11px;
  padding: 5px 6px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--bg);
  color: var(--text);
  box-sizing: border-box;
}
.onboard-static-custom {
  display: grid;
  grid-template-columns: minmax(0, 1.2fr) minmax(0, 1fr) minmax(0, 1fr);
  gap: 5px;
}
.onboard-static-custom.hidden {
  display: none;
}
.onboard-rescue-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.onboard-rescue-actions .btn {
  flex: 1;
  min-width: 0;
}
.tftp-tips-box {
  padding: 12px 14px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  font-size: 13.5px;
  line-height: 1.65;
  color: var(--text);
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.tftp-tips-step {
  display: flex;
  align-items: flex-start;
  gap: 8px;
}
.tftp-tips-num {
  flex: 0 0 auto;
  width: 20px;
  height: 20px;
  margin-top: 2px;
  border-radius: 50%;
  background: var(--primary-soft);
  color: var(--primary);
  font-size: 12px;
  font-weight: 700;
  display: inline-flex;
  align-items: center;
  justify-content: center;
}
.tftp-tips-text {
  flex: 1;
  min-width: 0;
}
.tftp-tips-box strong {
  font-weight: 700;
  color: var(--text);
}
.tftp-tips-box code {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 12.5px;
  padding: 1px 4px;
  border-radius: 4px;
  background: var(--primary-soft);
  color: var(--text);
}
.tftp-tips-box.hidden,
.tftp-action-hero.hidden {
  display: none;
}
.tftp-action-hero {
  padding: 12px 14px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border-strong);
  background: var(--primary-soft);
  color: var(--text);
  font-size: 13.5px;
  font-weight: 700;
  line-height: 1.5;
}
.tftp-action-hero.warn {
  border-color: rgba(245, 158, 11, 0.45);
  background: var(--amber-soft);
  color: var(--amber-text);
}
.tftp-action-hero.ok {
  border-color: rgba(48, 164, 108, 0.42);
  background: var(--green-soft);
  color: var(--green-text);
}
.tftp-step-row {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.tftp-step-row select {
  flex: 1;
  min-width: 110px;
  font-size: 11px;
  padding: 4px 6px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--bg);
  color: var(--text);
  box-sizing: border-box;
}
.tftp-progress-box {
  padding: 14px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.tftp-progress-box .wizard-step-title,
.tftp-progress-box .wizard-progress-pct {
  font-size: 13.5px;
  line-height: 1.45;
}
.tftp-progress-box.hidden,
.tftp-countdown-banner.hidden,
.tftp-manual-box.hidden {
  display: none;
}
.tftp-countdown-banner {
  padding: 12px 14px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(245, 158, 11, 0.4);
  background: rgba(245, 158, 11, 0.1);
  color: var(--text);
  font-size: 13.5px;
  line-height: 1.65;
  font-weight: 500;
}
.tftp-manual-box {
  padding: 6px 8px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(245, 158, 11, 0.35);
  background: rgba(245, 158, 11, 0.08);
  color: var(--muted);
  font-size: 11px;
  line-height: 1.45;
}
.tftp-oneclick-bar {
  display: flex;
  align-items: center;
  gap: 6px;
}
.tftp-oneclick-bar select {
  flex: 1;
  min-width: 0;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  font-size: 11px;
  padding: 6px 7px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--bg);
  color: var(--text);
  box-sizing: border-box;
}
.tftp-oneclick-btn {
  flex: 0 0 auto;
  white-space: nowrap;
  padding: 6px 12px;
  font-size: var(--text-l2);
  font-weight: 600;
}
.tftp-countdown-banner.ok {
  border-color: rgba(16, 185, 129, 0.42);
  background: rgba(16, 185, 129, 0.12);
  color: var(--green-text);
}
.tftp-manual-fold {
  border: 1px dashed var(--border);
  border-radius: var(--radius-md);
  padding: 5px 8px;
  background: var(--card-alt);
}
.tftp-manual-fold-summary {
  cursor: pointer;
  font-size: 11px;
  color: var(--muted);
  user-select: none;
  list-style: none;
}
.tftp-manual-fold-summary::-webkit-details-marker {
  display: none;
}
.tftp-manual-fold-body {
  margin-top: 6px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.btn.tftp-step-done {
  background: rgba(16, 185, 129, 0.12);
  border-color: rgba(16, 185, 129, 0.36);
  color: var(--green-text);
}
.wizard-pre-eula-box {
  margin-top: 10px;
  padding: 10px 12px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.wizard-pre-eula-box.hidden {
  display: none;
}
.wizard-pre-eula-desc {
  font-size: 12.5px;
  line-height: 1.6;
  color: var(--muted);
  padding-left: 23px;
}
.firewall-gentle-tip {
  margin-top: 10px;
  font-size: 13px;
  line-height: 1.6;
  color: var(--text-2);
  padding: 10px 12px;
  border-radius: var(--radius-md);
  background: rgba(59, 130, 246, 0.06);
  border: 1px solid rgba(59, 130, 246, 0.18);
}
.passcode-saved-box {
  margin-top: 6px;
  padding: 7px 9px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(16, 185, 129, 0.32);
  background: rgba(16, 185, 129, 0.07);
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.passcode-saved-box.hidden,
.passcode-saved-val.hidden {
  display: none;
}
.passcode-saved-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.passcode-saved-title {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text);
}
.passcode-saved-btns {
  display: flex;
  align-items: center;
  gap: 4px;
}
.passcode-saved-val {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 12px;
  font-weight: 600;
  color: var(--text);
  padding: 3px 6px;
  border-radius: 4px;
  background: var(--bg);
  border: 1px solid var(--border);
  user-select: all;
}
.passcode-saved-path {
  font-size: 10.5px;
  color: var(--muted);
  font-family: var(--font-mono);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.vps-host-port-row {
  display: grid;
  grid-template-columns: 7fr 3fr;
  gap: 8px;
  align-items: end;
}
.vps-host-port-row .bw-field,
.vps-host-port-row .vps-field {
  min-width: 0;
  margin-bottom: 0;
}
.ai-env-audit-summary {
  font-size: 11px;
  line-height: 1.45;
  color: var(--muted);
}
.ai-env-audit-summary.hidden {
  display: none;
}
.ai-env-audit-list {
  display: flex;
  flex-direction: column;
  gap: 5px;
}
.ai-env-audit-item {
  padding: 6px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  font-size: 11px;
  line-height: 1.4;
}
.ai-env-audit-item-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-weight: 600;
  color: var(--text);
}
.ai-env-audit-item-detail {
  margin-top: 2px;
  color: var(--muted);
  word-break: break-word;
}
.ai-env-audit-item-reason {
  margin-top: 2px;
  color: var(--amber-text);
  word-break: break-word;
}
.ai-env-clean-box {
  padding: 7px 8px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(245, 158, 11, 0.35);
  background: rgba(245, 158, 11, 0.08);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.ai-env-clean-box.hidden {
  display: none;
}
.ai-env-clean-note {
  font-size: 11px;
  line-height: 1.4;
  color: var(--muted);
}
.ai-env-confirm-label {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--text);
  cursor: pointer;
}
/* AI Safety Vault (ADR-061, compact 436x580) */
.vault-profile-line {
  font-size: 12px;
  line-height: 1.45;
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.vault-tz-line {
  margin-top: 3px;
  font-size: 11px;
  line-height: 1.4;
  color: var(--text-2);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.vault-tz-line.tz-active {
  color: var(--green-text);
  font-weight: 500;
}
.vault-tz-line.hidden {
  display: none;
}
.vault-svc-bar {
  margin-top: 7px;
  padding: 6px 8px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(255, 178, 36, 0.34);
  background: var(--amber-soft);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.vault-svc-bar.hidden {
  display: none;
}
.vault-svc-tip {
  font-size: 11px;
  line-height: 1.35;
  color: var(--amber-text);
  min-width: 0;
  flex: 1;
}
.vault-row {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 7px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
}
.vault-row-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}
.vault-row-info {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.vault-color-dot {
  width: 9px;
  height: 9px;
  border-radius: 50%;
  flex-shrink: 0;
  border: 1px solid var(--border-strong);
}
.vault-row-name {
  font-size: 12px;
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.vault-row-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}
.vault-row-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}
.vault-dedicated-wrap {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  color: var(--muted);
  cursor: pointer;
  min-width: 0;
  white-space: nowrap;
}
.vault-dedicated-wrap input[type="checkbox"] {
  margin: 0;
  cursor: pointer;
}
.vault-preflight-box {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  border: 1px solid rgba(239, 68, 68, 0.35);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 5px;
}
.vault-preflight-box.hidden {
  display: none;
}
.vault-preflight-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.vault-preflight-title {
  font-size: 12px;
  font-weight: 600;
  color: var(--red-text);
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.vault-preflight-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.vault-check-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-size: 11px;
  line-height: 1.4;
  color: var(--text-2);
  min-width: 0;
}
.vault-check-text {
  min-width: 0;
  flex: 1;
  word-break: break-word;
}
.vps-onboard-details {
  margin-top: 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  overflow: hidden;
}
.vps-onboard-details.vps-highlight {
  border-color: rgba(37, 99, 235, 0.45);
  background: var(--primary-soft);
}
.vps-onboard-summary {
  list-style: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 7px 9px;
  cursor: pointer;
  user-select: none;
  font-size: 12px;
  font-weight: 600;
  color: var(--text);
}
.vps-onboard-summary::-webkit-details-marker {
  display: none;
}
.vps-onboard-summary-title {
  min-width: 0;
  flex: 1;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.vps-onboard-summary-title::before {
  content: "▸ ";
  color: var(--muted);
  font-size: 11px;
}
.vps-onboard-details[open] .vps-onboard-summary-title::before {
  content: "▾ ";
}
.vps-onboard-body {
  padding: 0 9px 9px 9px;
  display: flex;
  flex-direction: column;
  gap: 7px;
  border-top: 1px solid var(--divider);
  background: var(--card);
}
.vps-form-grid {
  display: grid;
  grid-template-columns: 112px minmax(0, 1fr);
  align-items: end;
  gap: 8px;
  margin-top: 6px;
  min-width: 0;
}
.vps-form-grid + .vps-form-grid {
  margin-top: 0;
}
.vps-field {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}
.vps-field.hidden {
  display: none;
}
.vps-field-host {
  min-width: 0;
}
.vps-field-port {
  width: 100%;
  min-width: 0;
}
.vps-field-user {
  min-width: 0;
}
.vps-field-auth {
  width: 100%;
  min-width: 0;
}
.vps-label-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}
.vps-label {
  font-size: 11px;
  color: var(--muted);
  line-height: 1.2;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.vps-mini-action {
  border: none;
  background: transparent;
  color: var(--primary);
  font-size: 11px;
  font-weight: 500;
  padding: 0 2px;
  cursor: pointer;
  white-space: nowrap;
  flex-shrink: 0;
}
.vps-mini-action:hover {
  text-decoration: underline;
}
.vps-input,
.vps-textarea {
  width: 100%;
  box-sizing: border-box;
  padding: 5px 7px;
  border-radius: 6px;
  border: 1px solid var(--border-strong);
  background: var(--input-bg);
  color: var(--text);
  font-size: 12px;
  font-family: var(--font-sans);
  outline: none;
}
input.vps-input {
  height: 30px;
  min-height: 30px;
  line-height: 18px;
  padding: 5px 8px;
}
.vps-input:focus,
.vps-textarea:focus {
  border-color: var(--primary);
}
.vps-textarea {
  font-family: var(--font-mono);
  font-size: 11px;
  resize: vertical;
  min-height: 54px;
}
.vps-auth-seg {
  display: flex;
  align-items: center;
  height: 30px;
  min-height: 30px;
  padding: 2px;
  border-radius: 6px;
  background: var(--seg-bg);
  border: 1px solid var(--border);
  gap: 2px;
}
.vps-auth-btn {
  flex: 1;
  height: 100%;
  border: none;
  background: transparent;
  color: var(--muted);
  font-size: 11px;
  font-weight: 500;
  padding: 0;
  border-radius: 4px;
  cursor: pointer;
}
.vps-auth-btn.active {
  background: var(--tab-active-bg);
  color: var(--text);
  font-weight: 600;
  box-shadow: 0 1px 2px rgba(15, 23, 43, 0.08);
}
.vps-form-opt {
  align-items: center;
}
.vps-check-wrap {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11.5px;
  color: var(--text-2);
  cursor: pointer;
  white-space: nowrap;
  padding-top: 14px;
}
.vps-check-wrap input[type="checkbox"] {
  margin: 0;
  cursor: pointer;
}
.vps-privacy-note {
  font-size: 11px;
  color: var(--muted);
  line-height: 1.35;
}
.vps-action-row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.vps-action-stack {
  flex-direction: column;
  align-items: stretch;
  gap: 6px;
}
.vps-start-btn {
  width: 100%;
  justify-content: center;
}
.vps-field-help {
  font-size: 11px;
  line-height: 1.35;
  color: var(--muted);
}
.vps-adv-details {
  border: 1px dashed var(--border);
  border-radius: 6px;
  padding: 5px 8px;
  background: var(--card-alt);
}
.vps-adv-summary {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-2);
  cursor: pointer;
  user-select: none;
  list-style: none;
  display: flex;
  align-items: center;
  gap: 4px;
}
.vps-adv-summary::-webkit-details-marker {
  display: none;
}
.vps-adv-summary::before {
  content: '▸';
  font-size: 10px;
  color: var(--muted);
  transition: transform 0.15s ease;
}
.vps-adv-details[open] .vps-adv-summary::before {
  transform: rotate(90deg);
}
.vps-adv-body {
  margin-top: 7px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.vps-adv-body .vps-check-wrap {
  padding-top: 2px;
}
.vps-wb-handoff-btn {
  align-self: center;
  font-size: 11.5px;
  padding: 2px 4px;
}
.overview-exit-cta {
  margin-top: 7px;
  padding: 7px 9px;
  border-radius: 7px;
  border: 1px solid rgba(37, 99, 235, 0.28);
  background: var(--primary-soft);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.overview-exit-cta.hidden {
  display: none;
}
.overview-exit-cta-text {
  font-size: 11.5px;
  line-height: 1.35;
  color: var(--text);
  min-width: 0;
  flex: 1;
}
.vps-progress-box {
  padding: 7px 8px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 5px;
}
.vps-progress-box.hidden,
.vps-error-box.hidden,
.vps-success-box.hidden,
.vps-diag-row.hidden {
  display: none;
}
.vps-progress-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text);
}
.vps-progress-pct {
  color: var(--primary);
  font-variant-numeric: tabular-nums;
}
.vps-progress-track {
  width: 100%;
  height: 5px;
  border-radius: 999px;
  background: var(--border);
  overflow: hidden;
}
.vps-progress-fill {
  height: 100%;
  background: var(--primary);
  border-radius: 999px;
  transition: width 0.25s ease;
}
.vps-progress-msg {
  font-size: 11px;
  line-height: 1.4;
  color: var(--text-2);
  word-break: break-word;
}
.vps-logs-details {
  margin-top: 2px;
}
.vps-logs-summary {
  font-size: var(--text-l3);
  color: var(--muted);
  cursor: pointer;
  user-select: none;
}
.vps-logs-pre {
  margin: 4px 0 0 0;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  background: var(--log-bg);
  border: 1px solid var(--border);
  font-family: var(--font-mono);
  font-size: var(--text-l3);
  line-height: 1.5;
  color: var(--text-2);
  max-height: 110px;
  overflow-y: auto;
  white-space: pre-wrap;
  word-break: break-all;
}
.vps-error-box {
  padding: 7px 8px;
  border-radius: 6px;
  border: 1px solid rgba(229, 72, 77, 0.35);
  background: var(--red-soft);
  display: flex;
  flex-direction: column;
  gap: 5px;
}
.vps-error-msg {
  font-size: 11.5px;
  line-height: 1.4;
  color: var(--red-text);
  word-break: break-word;
}
.vps-error-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 2px;
}
.vps-error-actions.hidden {
  display: none;
}
.vps-diag-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.vps-diag-badge {
  min-width: 0;
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text);
  background: var(--card);
  border: 1px solid var(--border-strong);
  border-radius: 4px;
  padding: 2px 6px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.vps-success-box {
  padding: 9px 10px;
  border-radius: 6px;
  border: 1px solid rgba(4, 120, 87, 0.32);
  background: var(--green-soft);
  display: flex;
  flex-direction: column;
  align-items: stretch;
  gap: 7px;
}
.vps-success-msg {
  font-size: 11.5px;
  line-height: 1.4;
  color: var(--green-text);
  font-weight: 500;
  min-width: 0;
  word-break: break-word;
}
.vps-success-cta {
  width: 100%;
  justify-content: center;
}
.vps-cli-tip {
  padding: 10px 12px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border-strong);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.vps-cli-tip-main {
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-2);
}
.vps-cli-tip-more {
  border: 1px solid rgba(37, 99, 235, 0.28);
  border-radius: 8px;
  background: var(--primary-soft);
  padding: 8px 10px;
}
.vps-cli-tip-more summary.vps-cli-tip-summary,
.vps-cli-tip-more summary {
  cursor: pointer;
  list-style: none;
  user-select: none;
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 600;
  line-height: 1.4;
  color: var(--text);
}
.vps-cli-tip-more summary::-webkit-details-marker {
  display: none;
}
.vps-cli-tip-badge {
  flex-shrink: 0;
  padding: 2px 6px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  background: rgba(37, 99, 235, 0.16);
  color: var(--primary);
}
.vps-cli-tip-summary-text {
  flex: 1;
  min-width: 0;
}
.vps-cli-tip-chevron {
  flex-shrink: 0;
  color: var(--primary);
  transition: transform 0.16s ease;
}
.vps-cli-tip-more[open] .vps-cli-tip-chevron {
  transform: rotate(180deg);
}
.vps-cli-tip-sub {
  margin-top: 8px;
  font-size: 13.5px;
  color: var(--text);
  line-height: 1.6;
}
.vps-cli-tip-actions {
  margin-top: 10px;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.vps-cli-tip-jump-btn {
  border-color: rgba(37, 99, 235, 0.35);
  background: var(--primary-soft);
  color: var(--primary);
  font-weight: 600;
}
.vps-cli-tip-jump-btn:hover:not(:disabled) {
  border-color: var(--primary);
  background: var(--primary-soft);
  color: var(--primary);
}
.vps-mode-tabs {
  display: flex;
  gap: 3px;
  padding: 2px;
  margin-top: 7px;
  border-radius: 7px;
  background: var(--seg-bg);
  border: 1px solid var(--border);
}
.vps-mode-tab {
  flex: 1;
  min-width: 0;
  border: none;
  background: transparent;
  color: var(--muted);
  font-size: 11.5px;
  font-weight: 500;
  padding: 5px 6px;
  border-radius: 5px;
  cursor: pointer;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.vps-mode-tab.active {
  background: var(--tab-active-bg);
  color: var(--text);
  font-weight: 600;
  box-shadow: 0 1px 2px rgba(15, 23, 43, 0.08);
}
.vps-recommend-pane,
.vps-connect-pane {
  display: flex;
  flex-direction: column;
  gap: 7px;
  min-width: 0;
}
.vps-recommend-pane.hidden,
.vps-connect-pane.hidden {
  display: none;
}
.vps-connect-tip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 5px 8px;
  border-radius: 6px;
  background: var(--primary-soft);
  border: 1px solid rgba(37, 99, 235, 0.22);
  font-size: 11.5px;
  color: var(--text-2);
}
.vps-link-btn {
  border: none;
  background: transparent;
  color: var(--primary);
  font-size: 11.5px;
  font-weight: 600;
  padding: 0;
  cursor: pointer;
  white-space: nowrap;
}
.vps-link-btn:hover {
  text-decoration: underline;
}
.vps-rec-toolbar {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.vps-select {
  flex: 1;
  min-width: 0;
  box-sizing: border-box;
  padding: 4px 6px;
  border-radius: 6px;
  border: 1px solid var(--border-strong);
  background: var(--input-bg);
  color: var(--text);
  font-size: 11.5px;
  font-family: var(--font-sans);
  outline: none;
}
.vps-select:focus {
  border-color: var(--primary);
}
.vps-rec-scene-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.vps-scene-seg {
  width: 176px;
  flex-shrink: 0;
}
.vps-isp-summary {
  padding: 7px 8px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.vps-isp-summary-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.vps-isp-summary-title {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text);
  min-width: 0;
  flex: 1;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.vps-isp-advice {
  font-size: 11px;
  line-height: 1.45;
  color: var(--text-2);
  word-break: break-word;
}
.vps-rec-list {
  display: flex;
  flex-direction: column;
  gap: 7px;
  min-width: 0;
}
.vps-rec-card {
  padding: 8px 9px;
  border-radius: 7px;
  border: 1px solid var(--border);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}
.vps-rec-card-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 6px;
}
.vps-rec-card-badges {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}
.vps-ad-badge {
  display: inline-flex;
  align-items: center;
  padding: 1px 5px;
  border-radius: 4px;
  font-size: 10px;
  font-weight: 600;
  line-height: 1.3;
  color: var(--amber-text, #b45309);
  background: var(--amber-soft, rgba(245, 158, 11, 0.14));
  border: 1px solid rgba(245, 158, 11, 0.35);
  white-space: nowrap;
}
.vps-promo-desc {
  padding: 5px 7px;
  border-radius: 5px;
  background: var(--primary-soft);
  border: 1px solid rgba(37, 99, 235, 0.22);
  font-size: 11px;
  line-height: 1.35;
  color: var(--text);
  word-break: break-word;
}
.vps-compliance-note {
  font-size: 10.5px;
  line-height: 1.4;
  color: var(--muted);
  border-top: 1px solid var(--divider);
  padding-top: 5px;
  word-break: break-word;
}
.vps-rec-card-name {
  font-size: 12px;
  font-weight: 600;
  color: var(--text);
  line-height: 1.35;
  min-width: 0;
  flex: 1;
  word-break: break-word;
}
.vps-rec-card-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.vps-rec-chip {
  font-size: 10.5px;
  line-height: 1.25;
  padding: 2px 6px;
  border-radius: 4px;
  background: var(--card);
  border: 1px solid var(--border);
  color: var(--text-2);
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.vps-rec-card-advice {
  font-size: 11px;
  line-height: 1.4;
  color: var(--text-2);
  word-break: break-word;
}
.vps-card-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.vps-card-action-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  text-decoration: none;
  flex: 1;
  min-width: 0;
}
.vps-rec-footer {
  display: flex;
  justify-content: flex-end;
  padding-top: 2px;
}
.vps-query-row {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.vps-query-input {
  flex: 1;
  min-width: 0;
  font-size: 11.5px;
}
.vps-query-btn {
  flex-shrink: 0;
  white-space: nowrap;
}
.vps-detect-isp-btn {
  border-color: rgba(37, 99, 235, 0.35);
  background: var(--primary-soft);
  color: var(--primary);
  font-weight: 600;
}
.vps-detect-isp-btn:hover:not(:disabled) {
  border-color: var(--primary);
  background: var(--primary-soft);
  color: var(--primary);
}
.vps-empty-hint {
  padding: 5px 8px;
  border-radius: 6px;
  border: 1px dashed var(--border-strong);
  background: var(--card-alt);
  font-size: 11px;
  line-height: 1.45;
  color: var(--muted);
}
.vps-quick-nav {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 6px 8px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: var(--card-alt);
}
.vps-quick-nav.hidden {
  display: none;
}
.vps-quick-nav-row {
  display: flex;
  align-items: flex-start;
  gap: 6px;
}
.vps-quick-nav-label {
  width: 48px;
  font-size: 10.5px;
  line-height: 22px;
  color: var(--muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.vps-quick-nav-pills {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
}
.vps-quick-pill {
  border: 1px solid var(--border-strong);
  background: var(--card);
  color: var(--text-2);
  font-size: 11px;
  line-height: 1.2;
  padding: 3px 8px;
  border-radius: 999px;
  cursor: pointer;
  white-space: nowrap;
  transition: border-color 0.15s ease, color 0.15s ease, background 0.15s ease;
}
.vps-quick-pill:hover {
  border-color: var(--primary);
  color: var(--primary);
}
.vps-quick-pill.active {
  border-color: var(--primary);
  background: var(--primary-soft);
  color: var(--primary);
  font-weight: 600;
}
/* v1.12.0 Beginner 3-Step Minimalist Wizard Mode */
.popover-shell.wizard-mode-active #popoverTopbar,
.popover-shell.wizard-mode-active .popover-body {
  display: none;
}
.beginner-wizard-view {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-height: 0;
  overflow: hidden;
  background: var(--bg);
}
.beginner-wizard-view.hidden {
  display: none;
}
.bw-topbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 14px 8px;
  background: var(--topbar-bg);
  border-bottom: 1px solid var(--divider);
  flex-shrink: 0;
}
.bw-brand {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
}
.bw-title {
  font-size: var(--text-title);
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
}
.bw-exit-link {
  font-size: 11.5px;
  white-space: nowrap;
  flex-shrink: 0;
}
.bw-stepper {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 2px;
  padding: 8px 10px;
  background: var(--card);
  border-bottom: 1px solid var(--divider);
  flex-shrink: 0;
}
.bw-step {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 4px 6px;
  border-radius: 999px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--muted);
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  transition: background 0.15s ease, color 0.15s ease, border-color 0.15s ease;
}
.bw-step-num {
  width: 18px;
  height: 18px;
  border-radius: 999px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: 10.5px;
  font-weight: 700;
  background: var(--pill-bg);
  color: var(--muted);
  flex-shrink: 0;
}
.bw-step.active {
  background: var(--primary-soft);
  border-color: rgba(37, 99, 235, 0.28);
  color: var(--primary);
  font-weight: 600;
}
.bw-step.active .bw-step-num {
  background: var(--primary-btn);
  color: #ffffff;
}
.bw-step.done {
  color: var(--green-text);
}
.bw-step.done .bw-step-num {
  background: var(--green);
  color: #ffffff;
}
.bw-step-arrow {
  font-size: 11px;
  color: var(--muted);
  opacity: 0.55;
  flex-shrink: 0;
}
.bw-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overflow-x: hidden;
  padding: 12px 12px 0;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.bw-pane {
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-width: 0;
  padding-bottom: 12px;
}
.bw-sticky-footer {
  position: sticky;
  bottom: 0;
  z-index: 4;
  background: var(--card);
  border-top: 1px solid var(--divider);
  padding: 10px 14px;
  margin: 4px -14px -14px;
  border-radius: 0 0 var(--radius) var(--radius);
}
.bw-pane.hidden {
  display: none;
}
.bw-card {
  background: var(--card);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 14px;
  box-shadow: var(--card-shadow);
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-width: 0;
}
.bw-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.bw-card-title {
  font-size: 14px;
  font-weight: 600;
  color: var(--text);
}
.bw-card-desc {
  font-size: 12px;
  line-height: 1.5;
  color: var(--muted);
}
.bw-status-box {
  background: var(--card-alt);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.bw-status-main {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text);
  word-break: break-word;
}
.bw-status-sub {
  font-size: 11.5px;
  color: var(--muted);
  line-height: 1.45;
}
.bw-primary-btn {
  width: 100%;
  min-height: 38px;
  font-size: 13px;
  font-weight: 600;
  justify-content: center;
}
.bw-amber-card {
  background: var(--amber-soft);
  border: 1px solid rgba(255, 178, 36, 0.45);
  border-radius: var(--radius);
  padding: 11px 12px;
  display: flex;
  flex-direction: column;
  gap: 7px;
}
.bw-amber-card.hidden {
  display: none;
}
.bw-amber-head {
  display: flex;
  align-items: center;
  gap: 6px;
}
.bw-amber-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--amber-text);
}
.bw-amber-desc {
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--text-2);
}
.bw-existing-box {
  background: var(--card-alt);
  border: 1px solid rgba(37, 99, 235, 0.28);
  border-radius: var(--radius-md);
  padding: 11px 12px;
  display: flex;
  flex-direction: column;
  gap: 7px;
}
.bw-existing-box.hidden {
  display: none;
}
.bw-existing-badge {
  font-size: 11px;
  font-weight: 600;
  color: var(--green-text);
}
.bw-existing-title {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text);
}
.bw-existing-meta {
  font-size: 11.5px;
  color: var(--muted);
}
.bw-subtle-toggle {
  align-self: center;
  font-size: 11.5px;
  margin-top: 2px;
}
.bw-new-vps-box {
  display: flex;
  flex-direction: column;
  gap: 9px;
}
.bw-new-vps-box.hidden {
  display: none;
}
.bw-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}
.bw-field.hidden {
  display: none;
}
.bw-field-label-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.bw-label {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-2);
}
.bw-adv-grid {
  display: grid;
  grid-template-columns: 112px minmax(0, 1fr);
  gap: 8px;
  align-items: end;
}
.bw-fold {
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--card-alt);
  padding: 6px 9px;
}
.bw-day0-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px;
}
.bw-day0-btn {
  width: 100%;
  justify-content: center;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.vault-radar-bar {
  margin-top: 6px;
  padding: 6px 8px;
  border-radius: var(--radius-md);
  background: rgba(245, 158, 11, 0.12);
  border: 1px solid rgba(245, 158, 11, 0.35);
  color: var(--text);
  font-size: 11.5px;
  line-height: 1.4;
}
.telemetry-audit-box {
  background: var(--card-alt);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  padding: 8px 10px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.telemetry-audit-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.telemetry-blackbox-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px;
  margin-bottom: 6px;
}
.telemetry-select {
  height: 30px;
  padding: 2px 8px;
  font-size: 12px;
}
.telemetry-preview-trigger {
  width: 100%;
  justify-content: center;
}
.telemetry-preview-box {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.telemetry-preview-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.telemetry-preview-title {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text);
}
.telemetry-preview-pre {
  margin: 0;
  padding: 8px;
  border-radius: 6px;
  background: var(--bg);
  border: 1px solid var(--border);
  font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
  font-size: 11px;
  line-height: 1.45;
  color: var(--text);
  max-height: 200px;
  overflow: auto;
  white-space: pre;
}
.telemetry-preview-actions {
  display: flex;
  align-items: center;
  gap: 6px;
}
.bw-fold-summary {
  font-size: 11.5px;
  color: var(--muted);
  cursor: pointer;
  list-style: none;
  user-select: none;
}
.bw-fold-summary::-webkit-details-marker {
  display: none;
}
.bw-fold-body {
  margin-top: 8px;
  display: flex;
  flex-direction: column;
  gap: 7px;
}
.bw-inline-row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.bw-footer-note {
  text-align: center;
  padding-top: 2px;
}
.bw-exit-strip {
  background: var(--card-alt);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  padding: 8px 10px;
  font-size: 11.5px;
  color: var(--text-2);
  line-height: 1.45;
}
.bw-checklist {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.bw-check-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 7px 10px;
  border-radius: var(--radius-md);
  background: var(--card-alt);
  border: 1px solid var(--border);
  font-size: 12px;
  color: var(--text-2);
}
.bw-check-icon {
  width: 16px;
  text-align: center;
  font-weight: 700;
  color: var(--muted);
  flex-shrink: 0;
}
.bw-check-item.is-done {
  border-color: rgba(48, 164, 108, 0.35);
  background: var(--green-soft);
}
.bw-check-item.is-done .bw-check-icon {
  color: var(--green-text);
}
.bw-check-item.is-running {
  border-color: rgba(37, 99, 235, 0.35);
  background: var(--primary-soft);
}
.bw-check-item.is-running .bw-check-icon {
  color: var(--primary);
}
.bw-check-item.is-error {
  border-color: rgba(229, 72, 77, 0.35);
  background: var(--red-soft);
}
.bw-check-item.is-error .bw-check-icon {
  color: var(--red-text);
}
.bw-check-text {
  flex: 1;
  min-width: 0;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.bw-check-state {
  font-size: 11px;
  color: var(--muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.wizard-inline-setup-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: 8px;
}
.wizard-inline-setup-form.hidden {
  display: none;
}
.wizard-inline-setup-form input[type="password"] {
  width: 100%;
  box-sizing: border-box;
  font-size: 12px;
  padding: 6px 8px;
}
.wizard-eula-label {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  font-size: 13.5px;
  line-height: 1.55;
  color: var(--text);
  cursor: pointer;
  user-select: none;
}
.wizard-eula-label input[type="checkbox"] {
  margin: 3px 0 0;
  width: 15px;
  height: 15px;
  flex-shrink: 0;
}
.wizard-setup-submit-btn {
  width: 100%;
  min-height: 34px;
  font-size: 12.5px;
  font-weight: 600;
  justify-content: center;
}
.router-manage-row {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 0;
  border-top: 1px solid var(--border);
}
.router-manage-row:first-of-type {
  border-top: none;
  padding-top: 2px;
}
.router-manage-info {
  min-width: 0;
  flex: 1;
}
.router-manage-label {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text);
}
.router-manage-actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 5px;
  flex-shrink: 0;
}
.router-manage-maint-row {
  flex-wrap: wrap;
}
.router-manage-maint-row .router-manage-info {
  flex: 1 1 200px;
}
.router-manage-maint-row .router-manage-actions {
  flex-shrink: 1;
  max-width: 100%;
}
.router-manage-inline-row {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 4px 0 6px;
}
.router-manage-inline-row.hidden {
  display: none;
}
.router-manage-inline-row input {
  flex: 1;
  min-width: 0;
  font-size: 12px;
  padding: 5px 8px;
}
.router-manage-auth-row {
  margin: 6px 0;
  padding-top: 8px;
  border-top: 1px dashed var(--border);
}
.router-manage-auth-row.hidden {
  display: none;
}
.router-manage-auth-label {
  display: block;
  font-size: 11.5px;
  color: var(--muted);
  margin-bottom: 4px;
}
.router-manage-pass-wrap {
  position: relative;
  display: flex;
  align-items: center;
  flex: 1;
  min-width: 0;
}
.router-manage-pass-wrap input {
  width: 100%;
  padding-right: 30px;
}
.router-manage-eye-btn {
  position: absolute;
  right: 4px;
  top: 50%;
  transform: translateY(-50%);
  width: 24px;
  height: 24px;
  border: none;
  background: transparent;
  color: var(--muted);
  cursor: pointer;
  border-radius: 4px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: 13px;
  line-height: 1;
  padding: 0;
}
.router-manage-eye-btn:hover {
  color: var(--text);
  background: var(--btn-hover);
}
.pw-input-wrap {
  position: relative;
  display: flex;
  align-items: center;
  width: 100%;
  flex: 1;
  min-width: 0;
}
.pw-input-wrap > input {
  width: 100%;
  padding-right: 32px;
  box-sizing: border-box;
}
.pw-eye-btn {
  position: absolute;
  right: 4px;
  top: 50%;
  transform: translateY(-50%);
  width: 24px;
  height: 24px;
  border: none;
  background: transparent;
  color: var(--muted);
  cursor: pointer;
  border-radius: 4px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: 13px;
  line-height: 1;
  padding: 0;
}
.pw-eye-btn:hover {
  color: var(--text);
  background: var(--btn-hover);
}
.bw-pass-pair-box {
  margin-top: 8px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px dashed var(--border);
  background: var(--card-alt);
}
.bw-pass-pair-box.hidden {
  display: none;
}
.bw-pass-pair-title {
  font-size: 11.5px;
  color: var(--muted);
  margin-bottom: 6px;
}
.vps-collapse-bar {
  display: flex;
  justify-content: flex-end;
  margin-bottom: 6px;
}
.vps-collapse-bar.hidden {
  display: none;
}
.vps-reopen-link {
  font-size: 12px;
  color: var(--muted);
}
.vps-deploy-mode-seg {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 4px;
  width: 100%;
  height: auto;
  min-height: 32px;
}
.vps-deploy-mode-seg .vps-auth-btn {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  font-size: 11.5px;
  padding: 5px 6px;
}
/* 3.0 一键接入本机 AI 工具（本机固定入口 + Claude Code 双档 + WorkBuddy） */
.ai-facade-bar {
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--card-alt);
  margin-bottom: 8px;
  min-width: 0;
}
.ai-facade-url-row {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.ai-facade-lbl {
  font-size: 11.5px;
  color: var(--muted);
  white-space: nowrap;
  flex-shrink: 0;
}
.ai-facade-url {
  flex: 1;
  min-width: 0;
  font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
  font-size: 12px;
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.ai-facade-meta {
  margin-top: 4px;
  font-size: 11px;
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.ai-tool-card {
  padding: 9px 10px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--card-alt);
  margin-bottom: 8px;
  min-width: 0;
}
.ai-tool-card:last-of-type {
  margin-bottom: 4px;
}
.ai-tool-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}
.ai-tool-title-wrap {
  display: flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  flex: 1;
  overflow: hidden;
}
.ai-tool-name {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text);
  white-space: nowrap;
  flex-shrink: 0;
}
.ai-tool-path {
  margin-top: 4px;
  font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
  font-size: 11px;
  color: var(--muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.ai-tool-seg {
  margin-top: 7px;
  display: grid;
  grid-template-columns: 1fr 1fr;
  width: 100%;
}
.ai-tool-seg .seg-btn {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  font-size: 11.5px;
  padding: 5px 6px;
}
.ai-tool-actions {
  margin-top: 7px;
  display: flex;
  align-items: center;
  gap: 6px;
}
.ai-tool-probe {
  margin-top: 6px;
  font-size: 11px;
  color: var(--text-2);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.ai-tool-probe.ok {
  color: #16a34a;
}
.ai-tool-probe.warn {
  color: #d97706;
}
.ai-tool-receipt {
  margin-top: 6px;
  padding: 6px 8px;
  border-radius: 6px;
  border: 1px dashed var(--border-strong);
  background: var(--card);
  font-size: 11px;
  line-height: 1.45;
  color: var(--text-2);
  word-break: break-all;
}
.ai-tool-receipt-line {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.wizard-eula-link {
  appearance: none;
  border: none;
  background: transparent;
  padding: 0 1px;
  margin: 0;
  font: inherit;
  font-weight: 600;
  color: var(--primary);
  text-decoration: underline;
  text-underline-offset: 2px;
  cursor: pointer;
}
.wizard-eula-link:hover {
  color: var(--primary-hover);
}
.wizard-eula-link:focus-visible {
  outline: 2px solid var(--primary);
  outline-offset: 2px;
  border-radius: 3px;
}
.cairn-modal {
  padding: 0;
  border: none;
  background: transparent;
  color: var(--text);
  max-width: min(412px, calc(100vw - 20px));
  width: calc(100vw - 20px);
  max-height: calc(100vh - 28px);
  margin: auto;
  overflow: visible;
}
.cairn-modal::backdrop {
  background: rgba(9, 9, 11, 0.56);
  backdrop-filter: blur(3px);
}
.cairn-modal-box {
  display: flex;
  flex-direction: column;
  max-height: calc(100vh - 28px);
  background: var(--card);
  color: var(--text);
  border: 1px solid var(--border-strong);
  border-radius: var(--radius);
  box-shadow: var(--shadow);
  overflow: hidden;
}
.cairn-modal-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 12px;
  border-bottom: 1px solid var(--border);
  background: var(--card-alt);
  flex-shrink: 0;
}
.cairn-modal-title-row {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.cairn-modal-title {
  font-size: 13px;
  font-weight: 700;
  color: var(--text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.cairn-modal-body {
  padding: 10px 12px;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 10px;
  font-size: 11.5px;
  line-height: 1.55;
  color: var(--text-2);
}
.compliance-highlights {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  background: var(--primary-soft);
  border: 1px solid var(--border);
  color: var(--text);
}
.compliance-highlight-item {
  font-size: 11.5px;
  line-height: 1.5;
}
.compliance-full-text {
  display: flex;
  flex-direction: column;
  gap: 7px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  background: var(--card-alt);
  border: 1px solid var(--border);
}
.compliance-clause {
  font-size: 11.5px;
  line-height: 1.55;
  color: var(--text-2);
}
.compliance-clause strong {
  color: var(--text);
}
.cairn-modal-foot {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  padding: 9px 12px;
  border-top: 1px solid var(--border);
  background: var(--card-alt);
  flex-shrink: 0;
}
.compute-vps-card {
  padding: 0;
  overflow: hidden;
  transition: box-shadow 0.25s ease, border-color 0.25s ease;
}
.compute-vps-card.compute-vps-highlight {
  border-color: var(--primary);
  box-shadow: 0 0 0 2px var(--primary-soft);
}
.compute-vps-details {
  margin-top: 0;
  border: none;
  border-radius: 0;
  background: transparent;
}
.compute-vps-details > .vps-onboard-summary {
  padding: 10px 12px;
}
.compute-vps-body {
  padding: 8px 12px 12px 12px;
}
.compute-vps-desc {
  font-size: var(--text-l3);
  line-height: 1.5;
  color: var(--muted);
}
.compute-vps-cli-group {
  padding: 8px 10px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.compute-vps-cli-group-title {
  font-size: var(--text-l3);
  font-weight: 600;
  color: var(--text);
}
.compute-vps-cli-options {
  display: flex;
  flex-direction: column;
  gap: 5px;
}
.compute-vps-cli-opt {
  display: flex;
  align-items: center;
  gap: 7px;
  font-size: var(--text-l3);
  color: var(--text-2);
  cursor: pointer;
  user-select: none;
}
.compute-vps-cli-opt input[type="checkbox"] {
  width: 14px;
  height: 14px;
  margin: 0;
  accent-color: var(--primary);
  flex-shrink: 0;
}
.compute-vps-adv-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
  min-width: 0;
}
.compute-vps-adv-row .vps-field {
  min-width: 0;
  margin-bottom: 0;
}
.compute-vps-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 2px;
}
.compute-vps-start-btn {
  flex: 1;
}
.compute-vps-installed-clis {
  margin-top: 5px;
  padding: 5px 8px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card);
  color: var(--green-text);
  font-size: var(--text-l3);
  font-weight: 500;
  line-height: 1.45;
}
.compute-vps-installed-clis.hidden {
  display: none;
}
.compute-vps-lowmem-note {
  margin-top: 5px;
  padding: 5px 7px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  color: var(--text-2);
  font-size: var(--text-l4);
  line-height: 1.45;
}
.compute-vps-lowmem-note.hidden {
  display: none;
}
.compute-vps-auth-box {
  margin-top: 7px;
  padding: 8px 10px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card);
  display: flex;
  flex-direction: column;
  gap: 7px;
  min-width: 0;
}
.compute-vps-auth-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 4px 8px;
}
.compute-vps-auth-title {
  font-size: var(--text-l3);
  font-weight: 600;
  color: var(--text);
}
.compute-vps-auth-sub {
  font-size: var(--text-l4);
  color: var(--muted);
}
.compute-vps-auth-buttons {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}
.compute-vps-auth-cli-row {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.compute-vps-auth-cli-btn {
  flex: 1;
  min-width: 0;
  justify-content: center;
  white-space: normal;
  text-align: center;
  line-height: 1.35;
}
.compute-vps-auth-ready-badge {
  display: inline-flex;
  align-items: center;
  flex-shrink: 0;
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--green-soft);
  color: var(--green-text);
  font-size: var(--text-l4);
  font-weight: 600;
}
.compute-vps-auth-live {
  padding: 7px 9px;
  border-radius: var(--radius-md);
  border: 1px solid var(--border);
  background: var(--card-alt);
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}
.compute-vps-auth-live.hidden {
  display: none;
}
.compute-vps-auth-live.is-done {
  border-color: var(--green);
  background: var(--green-soft);
}
.compute-vps-auth-live.is-error {
  border-color: var(--red);
  background: var(--red-soft);
}
.compute-vps-auth-status-msg {
  font-size: var(--text-l3);
  line-height: 1.45;
  color: var(--text);
  word-break: break-word;
}
.compute-vps-auth-live.is-done .compute-vps-auth-status-msg {
  color: var(--green-text);
  font-weight: 600;
}
.compute-vps-auth-live.is-error .compute-vps-auth-status-msg {
  color: var(--red-text);
}
.compute-vps-auth-device-code {
  font-family: var(--font-mono);
  font-size: var(--text-l3);
  font-weight: 600;
  color: var(--primary);
  padding: 4px 8px;
  border-radius: var(--radius-md);
  background: var(--primary-soft);
  align-self: flex-start;
  user-select: all;
}
.compute-vps-auth-device-code.hidden {
  display: none;
}
.compute-vps-auth-code-row {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.compute-vps-auth-code-row.hidden {
  display: none;
}
.compute-vps-auth-code-input {
  flex: 1;
  min-width: 0;
}
.compute-vps-auth-live-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.compute-vps-auth-req-note {
  margin-top: 6px;
  font-size: 11px;
  line-height: 1.45;
  color: var(--muted);
}
.compute-vps-auth-copy-note {
  margin-top: 4px;
  font-size: 11px;
  line-height: 1.45;
  color: var(--muted);
}
.compute-vps-cached-cred-note {
  margin-top: 4px;
  font-size: 11px;
  line-height: 1.4;
  color: var(--green-text);
}
.footer-left {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.footer-copy-pw {
  color: var(--primary);
  font-weight: 500;
}
.compute-vps-success-actions {
  margin-top: 7px;
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
</style>
</head>
`
