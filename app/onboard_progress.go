package main

import (
	"context"
	"fmt"
	"time"
)

// OnboardProgressStage describes one step in the shared 6-stage onboarding baton.
type OnboardProgressStage struct {
	Step    int    `json:"step"`
	Key     string `json:"key"`
	Title   string `json:"title"`
	Status  string `json:"status"` // "done" | "active" | "pending"
	Owner   string `json:"owner"`  // "workbuddy" | "helper" | "both"
	Summary string `json:"summary"`
}

// OnboardProgressReport is the live computed 6-stage onboarding state machine shared by Helper UI and WorkBuddy MCP.
type OnboardProgressReport struct {
	OK                       bool                   `json:"ok"`
	CheckedAt                string                 `json:"checked_at"`
	CurrentStage             int                    `json:"current_stage"`
	CurrentStageKey          string                 `json:"current_stage_key"`
	CurrentStageTitle        string                 `json:"current_stage_title"`
	CompletedCount           int                    `json:"completed_count"`
	TotalStages              int                    `json:"total_stages"`
	AllDone                  bool                   `json:"all_done"`
	OfflineMode              bool                   `json:"offline_mode"`
	Paired                   bool                   `json:"paired"`
	CairnRouterFound         bool                   `json:"cairn_router_found"`
	ReadyForWorkBuddyHandoff bool                   `json:"ready_for_workbuddy_handoff"`
	NextAction               string                 `json:"next_action"`
	RelayPrompt              string                 `json:"relay_prompt"`
	Stages                   []OnboardProgressStage `json:"stages"`
}

// OnboardProgressInput holds live signals gathered without creating redundant persistent state files.
type OnboardProgressInput struct {
	WorkBuddyReady   bool
	WorkBuddyFound   bool
	Paired           bool
	CairnRouterFound bool
	StockRouterFound bool
	PublicInternetOK bool
	ExitProfileReady bool
	ExitProfileLabel string
	VaultCount       int
	VaultLaunched    bool
	EnvAuditClean    bool
	EnvIssueCount    int
}

// ComputeOnboardProgress calculates the deterministic 6-stage onboarding progress from live signals.
func ComputeOnboardProgress(in OnboardProgressInput) OnboardProgressReport {
	stage1Done := in.WorkBuddyReady
	stage2Done := !in.StockRouterFound && (in.Paired || in.CairnRouterFound) && in.PublicInternetOK
	stage3Done := in.Paired && in.ExitProfileReady
	stage4Done := in.VaultCount > 0
	stage5Done := in.VaultCount > 0 && in.VaultLaunched
	stage6Done := in.EnvAuditClean && stage1Done && stage2Done && stage3Done

	doneFlags := []bool{stage1Done, stage2Done, stage3Done, stage4Done, stage5Done, stage6Done}
	defs := []struct {
		key   string
		title string
		owner string
	}{
		{"workbuddy_linked", "关联 WorkBuddy", "helper"},
		{"router_flashed_online", "刷机与首次通网", "both"},
		{"exit_ready", "路由器与出口就绪", "workbuddy"},
		{"ai_vault_ready", "创建 AI 安全舱", "helper"},
		{"account_ready", "账号准备", "both"},
		{"local_env_clean", "本机 AI 环境体检", "helper"},
	}

	summaries := []string{
		func() string {
			if stage1Done {
				return "cairn-desktop MCP 与开箱 Skill 已就绪"
			}
			if in.WorkBuddyFound {
				return "已发现 WorkBuddy，点击一键配置即可关联"
			}
			return "建议安装并关联 WorkBuddy 开启自动装机"
		}(),
		func() string {
			if stage2Done {
				return "成蹊 CairnOS 已连通且公网访问正常"
			}
			if in.StockRouterFound {
				return "检测到直连原厂/过渡路由器，待上传固件并刷入成蹊系统"
			}
			if !in.PublicInternetOK {
				return "当前处于断网期，请用电脑助手「离线一键急救」完成探测与刷机"
			}
			if in.CairnRouterFound {
				return "已检测到成蹊 CairnOS，请确认宽带网线已插好"
			}
			return "待刷入成蹊系统并接入宽带首次通网"
		}(),
		func() string {
			if stage3Done {
				if in.ExitProfileLabel != "" {
					return "固定出口已就绪（" + in.ExitProfileLabel + "）"
				}
				return "路由器已配对且固定出口在线"
			}
			if !in.Paired {
				return "待配对路由器并检查固定出口线路"
			}
			return "路由器已配对，请在管理台或 WorkBuddy 中确认固定出口就绪"
		}(),
		func() string {
			if stage4Done {
				return fmt.Sprintf("已创建 %d 个独立 AI 安全舱", in.VaultCount)
			}
			return "尚未创建 AI 安全舱，建议在「护航 → AI 安全舱」一键创建"
		}(),
		func() string {
			if stage5Done {
				return "已启动过 AI 安全舱，可随时登录使用账号"
			}
			if stage4Done {
				return "请启动 AI 安全舱并登录你的 AI 账号"
			}
			return "创建 AI 安全舱后在隔离环境登录账号"
		}(),
		func() string {
			if stage6Done {
				return "代理环境变量、系统代理、虚拟网卡与固定出口均干净"
			}
			if in.EnvIssueCount > 0 {
				return fmt.Sprintf("发现 %d 项本机环境提醒，请在「本机 AI 环境体检」确认清理", in.EnvIssueCount)
			}
			return "等待出口就绪后完成本机 AI 客户端环境体检"
		}(),
	}

	stages := make([]OnboardProgressStage, 0, 6)
	completedCount := 0
	currentIdx := -1
	for i := 0; i < 6; i++ {
		st := "pending"
		if doneFlags[i] {
			st = "done"
			completedCount++
		} else if currentIdx == -1 {
			st = "active"
			currentIdx = i
		}
		stages = append(stages, OnboardProgressStage{
			Step:    i + 1,
			Key:     defs[i].key,
			Title:   defs[i].title,
			Status:  st,
			Owner:   defs[i].owner,
			Summary: summaries[i],
		})
	}

	allDone := completedCount == 6
	if currentIdx == -1 {
		currentIdx = 5
	}
	cur := stages[currentIdx]
	readyHandoff := !in.StockRouterFound && (in.Paired || in.CairnRouterFound) && in.PublicInternetOK

	nextAction := cur.Summary
	if allDone {
		nextAction = "6 步开箱已全部完成，可以放心使用全球 AI 工具。"
	}

	relayPrompt := fmt.Sprintf("网络已通，请调用 onboard_progress 读取我当前开箱进度（当前第 %d/6 步：%s），直接从下一步接着带我配置，无需重复已完成的步骤。", cur.Step, cur.Title)
	if allDone {
		relayPrompt = "我的 6 步开箱和本机 AI 环境体检已全部完成，请调用 onboard_progress 帮我确认最终状态。"
	}

	return OnboardProgressReport{
		OK:                       true,
		CheckedAt:                time.Now().Format(time.RFC3339),
		CurrentStage:             cur.Step,
		CurrentStageKey:          cur.Key,
		CurrentStageTitle:        cur.Title,
		CompletedCount:           completedCount,
		TotalStages:              6,
		AllDone:                  allDone,
		OfflineMode:              !in.PublicInternetOK,
		Paired:                   in.Paired,
		CairnRouterFound:         in.CairnRouterFound,
		ReadyForWorkBuddyHandoff: readyHandoff,
		NextAction:               nextAction,
		RelayPrompt:              relayPrompt,
		Stages:                   stages,
	}
}

// CollectOnboardProgressLive gathers real-time local + router signals and computes the 6-stage progress report.
func CollectOnboardProgressLive(ctx context.Context, env PathsEnv, app *AppController, offline *onboardOfflineDeps) OnboardProgressReport {
	return collectOnboardProgressLiveWithHooks(ctx, env, app, offline, GetPairingCachePath(), GetHelperSettingsPath(), FetchRouterExitProfile)
}

func collectOnboardProgressLiveWithHooks(
	ctx context.Context,
	env PathsEnv,
	app *AppController,
	offline *onboardOfflineDeps,
	pairingPath string,
	settingsPath string,
	fetchExitFn func(ctx context.Context, baseURL, token string) ExitProfileFetchResult,
) OnboardProgressReport {
	if ctx == nil {
		ctx = context.Background()
	}
	if offline == nil {
		offline = defaultOnboardOfflineDeps()
	}
	onboard := offline.onboard
	if onboard == nil {
		onboard = defaultOnboardToolDeps()
		offline.onboard = onboard
	}
	paired := false
	cached, cacheErr := ReadPairingCacheAt(pairingPath)
	diskPaired := cacheErr == nil && cached != nil && cached.RouterIP != "" && cached.McpToken != ""
	if app != nil {
		app.mu.RLock()
		memPaired := app.creds != nil && app.creds.McpToken != ""
		app.mu.RUnlock()
		// Do not treat stale in-memory credentials as paired when pairing.json is missing on disk.
		if memPaired && diskPaired {
			paired = true
		}
	} else if diskPaired {
		paired = true
	}

	statusRep := BuildOnboardStatusReportWithEnv(env, paired)

	// Fast network + router check (avoid redundant collectNICs calls when unpaired)
	publicOK := false
	cairnFound := paired
	stockFound := false
	if !cairnFound {
		probe := offline.RunOfflineRouterProbe(ctx, paired)
		cairnFound = probe.CairnRouterFound
		stockFound = probe.StockRouterFound
		publicOK = probe.PublicInternetOK
	} else {
		nics := onboard.collectNICs(ctx)
		for _, nic := range nics {
			if nic.Status == "up" && nic.InternetOK {
				publicOK = true
				break
			}
		}
		if !publicOK && offline.probeQuick != nil {
			publicOK = offline.probeQuick(ctx)
		}
	}

	// Vaults & ExitProfile (works in both GUI AppController mode and --mcp-local-stdio mode)
	vaultCount := 0
	vaultLaunched := false
	exitReady := false
	exitLabel := ""

	var vm *VaultManager
	if app != nil {
		vm = app.VaultManager()
	} else {
		vm = NewVaultManager(nil)
	}
	if vm != nil {
		vm.mu.RLock()
		vaults := vm.loadVaultsLocked()
		vm.mu.RUnlock()
		vaultCount = len(vaults)
		for _, v := range vaults {
			if v.LastLaunchedAt != "" {
				vaultLaunched = true
				break
			}
		}
	}
	if paired {
		epCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		ep := fetchExitProfileFromAppOrCache(epCtx, app, pairingPath, fetchExitFn)
		cancel()
		if ep.OK && ep.Profile != nil && ep.Profile.Ready && ep.Profile.Online && !ep.Profile.DriftDetected {
			exitReady = true
			exitLabel = ep.Profile.CountryCode
			if ep.Profile.City != "" {
				if exitLabel != "" {
					exitLabel += " · " + ep.Profile.City
				} else {
					exitLabel = ep.Profile.City
				}
			}
		}
	}

	auditDeps := buildLocalAIEnvAuditDepsWithPaths(app, pairingPath, settingsPath, fetchExitFn)
	auditDeps.fetchExitProfile = func(_ context.Context) ExitProfileFetchResult {
		if exitReady {
			return ExitProfileFetchResult{
				OK:     true,
				Paired: paired,
				Profile: &ExitProfile{
					Ready:       true,
					Online:      true,
					CountryCode: exitLabel,
				},
			}
		}
		return ExitProfileFetchResult{OK: false, Paired: paired}
	}
	audit := RunLocalAIEnvAudit(ctx, auditDeps)

	return ComputeOnboardProgress(OnboardProgressInput{
		WorkBuddyReady:   statusRep.WorkBuddy.Ready,
		WorkBuddyFound:   statusRep.WorkBuddy.Installed,
		Paired:           paired,
		CairnRouterFound: cairnFound,
		StockRouterFound: stockFound,
		PublicInternetOK: publicOK,
		ExitProfileReady: exitReady,
		ExitProfileLabel: exitLabel,
		VaultCount:       vaultCount,
		VaultLaunched:    vaultLaunched,
		EnvAuditClean:    audit.Clean,
		EnvIssueCount:    audit.IssueCount,
	})
}
