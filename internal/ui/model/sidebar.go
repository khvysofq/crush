package model

import (
	"cmp"
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/logo"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/layout"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// modelInfo renders the current model information including reasoning
// settings and context usage/cost for the sidebar.
func (m *UI) modelInfo(width int) string {
	model := m.selectedLargeModel()
	reasoningInfo := ""
	providerName := ""

	if model != nil {
		// Get provider name first
		providerConfig, ok := m.com.Config().Providers.Get(model.ModelCfg.Provider)
		if ok {
			providerName = providerConfig.Name

			// Only check reasoning if model can reason
			if model.CatwalkCfg.CanReason {
				if len(model.CatwalkCfg.ReasoningLevels) == 0 {
					if model.ModelCfg.Think {
						reasoningInfo = "Thinking On"
					} else {
						reasoningInfo = "Thinking Off"
					}
				} else {
					formatter := cases.Title(language.English, cases.NoLower)
					reasoningEffort := cmp.Or(model.ModelCfg.ReasoningEffort, model.CatwalkCfg.DefaultReasoningEffort)
					reasoningInfo = formatter.String(fmt.Sprintf("Reasoning %s", reasoningEffort))
				}
			}
		}
	}

	var modelContext *common.ModelContextInfo
	if model != nil && m.session != nil {
		contextUsed := m.session.CompletionTokens + m.session.PromptTokens
		cost := m.session.Cost
		if m.engineRunning {
			engineTokens, engineCost := m.engineTotals()
			contextUsed += engineTokens
			cost += engineCost
		}
		modelContext = &common.ModelContextInfo{
			ContextUsed:  contextUsed,
			Cost:         cost,
			ModelContext: model.CatwalkCfg.ContextWindow,
		}
	}
	return common.ModelInfo(m.com.Styles, model.CatwalkCfg.Name, providerName, reasoningInfo, modelContext, width)
}

// getDynamicHeightLimits will give us the num of items to show in each section based on the hight
// some items are more important than others.
func getDynamicHeightLimits(availableHeight int) (maxFiles, maxLSPs, maxMCPs int) {
	const (
		minItemsPerSection      = 2
		defaultMaxFilesShown    = 10
		defaultMaxLSPsShown     = 8
		defaultMaxMCPsShown     = 8
		minAvailableHeightLimit = 10
	)

	// If we have very little space, use minimum values
	if availableHeight < minAvailableHeightLimit {
		return minItemsPerSection, minItemsPerSection, minItemsPerSection
	}

	// Distribute available height among the three sections
	// Give priority to files, then LSPs, then MCPs
	totalSections := 3
	heightPerSection := availableHeight / totalSections

	// Calculate limits for each section, ensuring minimums
	maxFiles = max(minItemsPerSection, min(defaultMaxFilesShown, heightPerSection))
	maxLSPs = max(minItemsPerSection, min(defaultMaxLSPsShown, heightPerSection))
	maxMCPs = max(minItemsPerSection, min(defaultMaxMCPsShown, heightPerSection))

	// If we have extra space, give it to files first
	remainingHeight := availableHeight - (maxFiles + maxLSPs + maxMCPs)
	if remainingHeight > 0 {
		extraForFiles := min(remainingHeight, defaultMaxFilesShown-maxFiles)
		maxFiles += extraForFiles
		remainingHeight -= extraForFiles

		if remainingHeight > 0 {
			extraForLSPs := min(remainingHeight, defaultMaxLSPsShown-maxLSPs)
			maxLSPs += extraForLSPs
			remainingHeight -= extraForLSPs

			if remainingHeight > 0 {
				maxMCPs += min(remainingHeight, defaultMaxMCPsShown-maxMCPs)
			}
		}
	}

	return maxFiles, maxLSPs, maxMCPs
}

// engineInfo renders the engine status section for the sidebar, showing
// the current phase, its status, and completed/failed phase history.
func (m *UI) engineInfo(width int) string {
	if !m.engineRunning {
		return ""
	}

	t := m.com.Styles
	title := t.ResourceGroupTitle.Render("Engine")
	title = common.Section(t, title, width)

	var lines []string

	if m.engineCurrentPhase != "" {
		icon := statusIcon(t, m.enginePhaseStatus)
		phase := m.engineCurrentPhase
		detail := ""
		if m.enginePhaseMaxAttempts > 0 {
			detail = fmt.Sprintf(" (%d/%d)", m.enginePhaseAttempt, m.enginePhaseMaxAttempts)
		}
		lines = append(lines, fmt.Sprintf("%s %s%s %s",
			icon, t.ResourceStatus.Render(phase), detail,
			t.ResourceAdditionalText.Render(m.enginePhaseStatus)))
	}

	for _, p := range m.engineCompletedPhases {
		if p == m.engineCurrentPhase {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s %s",
			t.ResourceOnlineIcon.String(),
			t.ResourceAdditionalText.Render(p)))
	}
	for _, p := range m.engineFailedPhases {
		if p == m.engineCurrentPhase {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s %s",
			t.ResourceErrorIcon.String(),
			t.ResourceAdditionalText.Render(p)))
	}

	if len(lines) == 0 {
		lines = append(lines, t.ResourceAdditionalText.Render("Starting…"))
	}

	list := strings.Join(lines, "\n")
	return lipgloss.NewStyle().Width(width).Render(fmt.Sprintf("%s\n\n%s", title, list))
}

// statusIcon returns the appropriate icon style for an engine phase status.
func statusIcon(t *styles.Styles, status string) string {
	switch status {
	case "passed":
		return t.ResourceOnlineIcon.String()
	case "failed":
		return t.ResourceErrorIcon.String()
	case "running", "retrying":
		return t.ResourceBusyIcon.String()
	case "validating":
		return t.ResourceBusyIcon.String()
	default:
		return t.ResourceOfflineIcon.String()
	}
}

// sidebar renders the chat sidebar containing session title, working
// directory, model info, file list, LSP status, and MCP status.
func (m *UI) drawSidebar(scr uv.Screen, area uv.Rectangle) {
	if m.session == nil {
		return
	}

	const logoHeightBreakpoint = 30

	t := m.com.Styles
	width := area.Dx()
	height := area.Dy()

	title := t.Muted.Width(width).MaxHeight(2).Render(m.session.Title)
	cwd := common.PrettyPath(t, m.com.Config().WorkingDir(), width)
	sidebarLogo := m.sidebarLogo
	if height < logoHeightBreakpoint {
		sidebarLogo = logo.SmallRender(m.com.Styles, width)
	}
	blocks := []string{
		sidebarLogo,
		title,
		"",
		cwd,
		"",
		m.modelInfo(width),
		"",
	}

	sidebarHeader := lipgloss.JoinVertical(
		lipgloss.Left,
		blocks...,
	)

	engineSection := m.engineInfo(width)
	engineHeight := 0
	if engineSection != "" {
		engineHeight = lipgloss.Height(engineSection) + 1 // +1 for blank separator line
	}

	_, remainingHeightArea := layout.SplitVertical(m.layout.sidebar, layout.Fixed(lipgloss.Height(sidebarHeader)))
	remainingHeight := remainingHeightArea.Dy() - 10 - engineHeight
	maxFiles, maxLSPs, maxMCPs := getDynamicHeightLimits(remainingHeight)

	lspSection := m.lspInfo(width, maxLSPs, true)
	mcpSection := m.mcpInfo(width, maxMCPs, true)
	filesSection := m.filesInfo(m.com.Config().WorkingDir(), width, maxFiles, true)

	sections := []string{sidebarHeader}
	if engineSection != "" {
		sections = append(sections, engineSection, "")
	}
	sections = append(sections,
		filesSection, "",
		lspSection, "",
		mcpSection,
	)

	uv.NewStyledString(
		lipgloss.NewStyle().
			MaxWidth(width).
			MaxHeight(height).
			Render(
				lipgloss.JoinVertical(
					lipgloss.Left,
					sections...,
				),
			),
	).Draw(scr, area)
}
