// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package nodesview

import (
	"fmt"
	"github.com/Eldara-Tech/swarmcli/v2/ui"
	"github.com/Eldara-Tech/swarmcli/v2/ui/dialog"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func (m *Model) FrameTitle() string {
	// Count over the post-`/`-filter rows so the header tracks the filter.
	managers := 0
	for _, n := range m.List.Filtered {
		if n.Manager {
			managers++
		}
	}
	base := fmt.Sprintf("Nodes (%d total, %d manager%s)", len(m.List.Filtered), managers, plural(managers))
	// Pre-style the plain base: appending the ANSI FilterFragment would otherwise
	// make styleFrameTitle treat the whole title as pre-styled and skip
	// FrameTitleStyle, dropping the base's colour.
	return ui.FrameTitleStyle.Render(base) + ui.FilterFragment(m.List.Query)
}

func (m *Model) FrameHeader() string { return m.List.RenderHeader() }
func (m *Model) FrameFooter() string { return m.List.RenderFooter() }

func (m *Model) FrameContent() string {
	header := m.FrameHeader()
	footer := m.FrameFooter()
	frame := ui.ComputeFrameDimensions(
		m.List.Viewport.Width, m.List.Viewport.Height,
		m.List.Viewport.Width, m.List.Viewport.Height,
		header, footer,
	)
	content := m.List.VisibleContent(frame.DesiredContentLines)

	width := frame.FrameWidth
	if m.labelInputDialog {
		content = ui.OverlayCentered(content, m.renderLabelInputDialog(), width, 0)
	} else if m.labelRemoveDialog {
		content = ui.OverlayCentered(content, m.renderLabelRemoveDialog(), width, 0)
	} else if m.availabilityDialog {
		content = ui.OverlayCentered(content, m.renderAvailabilityDialog(), width, 0)
	} else if m.confirmDialog.Visible {
		content = ui.OverlayCentered(content, m.confirmDialog.View(), width, 0)
	} else if m.joinRoleDialog {
		content = ui.OverlayCentered(content, renderChoiceDialog(" Add Node ", []string{"Worker", "Manager"}, m.joinRoleSelection), width, 0)
	} else if m.joinDialog {
		// Centred on the content rather than the frame: this dialog grows to
		// the content's full width, and the frame's extra columns would push
		// its right edge out of the content.
		contentWidth := m.List.Viewport.Width
		content = ui.OverlayCentered(content, m.renderJoinDialog(contentWidth), contentWidth, 0)
	}

	return content
}

func (m *Model) View() string {
	if !m.Visible {
		return ""
	}
	return ui.RenderViewFrame(m.FrameTitle(), m.FrameHeader(), m.FrameContent(), m.FrameFooter(),
		m.List.Viewport.Width, m.List.Viewport.Height, false)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// formatLabels converts label map to comma-separated key=value string
func formatLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return "-"
	}

	var parts []string
	for k, v := range labels {
		parts = append(parts, fmt.Sprintf("%s=%s", k, v))
	}
	// Sort for consistent display
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// renderAvailabilityDialog renders the availability selection dialog
func (m *Model) renderAvailabilityDialog() string {
	return renderChoiceDialog(" Set Node Availability ", []string{"Active", "Pause", "Drain"}, m.availabilitySelection)
}

// renderChoiceDialog renders a pick-one list of options with selected highlighted
func renderChoiceDialog(title string, options []string, selected int) string {
	helpText := "↑/↓ Navigate • Enter Confirm • Esc Cancel"
	contentWidth := lipgloss.Width(helpText) + 2 // the help's padding

	titleStyle := dialog.TitleStyle.Width(contentWidth)
	optionStyle := dialog.ItemStyle.Width(contentWidth)
	selectedStyle := dialog.SelectedStyle.Width(contentWidth)
	helpStyle := dialog.HelpStyle.Width(contentWidth)
	borderStyle := dialog.BorderStyle.Width(contentWidth + dialog.BoxInsetColumns)

	var lines []string
	lines = append(lines, titleStyle.Render(title))

	for i, option := range options {
		prefix := "  "
		if i == selected {
			prefix = "> "
			lines = append(lines, selectedStyle.Render(prefix+option))
		} else {
			lines = append(lines, optionStyle.Render(prefix+option))
		}
	}

	lines = append(lines, helpStyle.Render(helpText))

	content := strings.Join(lines, "\n")
	return borderStyle.Render(content)
}

// renderLabelInputDialog renders the label input dialog
func (m *Model) renderLabelInputDialog() string {
	titleStyle := dialog.TitleStyle.Background(dialog.AccentEdit)

	inputStyle := lipgloss.NewStyle().
		Foreground(dialog.BrightFg).
		Bold(true)

	helpStyle := lipgloss.NewStyle().
		Foreground(dialog.HelpFg).
		Italic(true)

	borderStyle := dialog.BorderStyle.BorderForeground(dialog.AccentEdit).Padding(1, 2)

	var lines []string
	lines = append(lines, titleStyle.Render("Add Node Label"))
	lines = append(lines, "")
	lines = append(lines, inputStyle.Render(m.labelInputValue+"█"))
	lines = append(lines, "")
	lines = append(lines, helpStyle.Render("Format: key=value • Enter Confirm • Esc Cancel"))

	content := strings.Join(lines, "\n")
	return borderStyle.Render(content)
}

// renderLabelRemoveDialog renders the label removal dialog
func (m *Model) renderLabelRemoveDialog() string {
	titleStyle := dialog.TitleStyle.Background(dialog.AccentEdit)

	optionStyle := lipgloss.NewStyle().
		Foreground(dialog.MutedFg)

	selectedStyle := lipgloss.NewStyle().
		Foreground(dialog.BrightFg).
		Bold(true)

	helpStyle := lipgloss.NewStyle().
		Foreground(dialog.HelpFg).
		Italic(true)

	borderStyle := dialog.BorderStyle.BorderForeground(dialog.AccentEdit).Padding(1, 2)

	var lines []string
	lines = append(lines, titleStyle.Render("Remove Node Label"))
	lines = append(lines, "")

	for i, label := range m.labelRemoveLabels {
		prefix := "  "
		if i == m.labelRemoveSelection {
			prefix = "> "
			lines = append(lines, selectedStyle.Render(prefix+label))
		} else {
			lines = append(lines, optionStyle.Render(prefix+label))
		}
	}

	lines = append(lines, "")
	helpText := "↑/↓ Navigate • Enter Confirm • Esc Cancel"
	lines = append(lines, helpStyle.Render(helpText))

	content := strings.Join(lines, "\n")
	return borderStyle.Render(content)
}

// renderJoinDialog renders the command that joins a new host to the swarm, in
// at most width columns.
func (m *Model) renderJoinDialog(width int) string {
	// A row's padding, the box's inset and its border.
	textWidth := width - 2 - dialog.BoxInsetColumns - 2
	intro := fmt.Sprintf("Run this on the new host to join it as a %s:", m.joinRole)
	commandLines := shellLines(m.joinCommand, textWidth)
	help := "y Copy • r Rotate token • Esc Close"

	contentWidth := 0
	for _, line := range append([]string{intro, help, m.joinStatus}, commandLines...) {
		contentWidth = max(contentWidth, lipgloss.Width(line))
	}
	contentWidth = min(contentWidth, textWidth) + 2

	titleStyle := dialog.TitleStyle.Width(contentWidth)
	rowStyle := dialog.ItemStyle.Width(contentWidth)
	commandStyle := rowStyle.Foreground(dialog.BrightFg).Bold(true)
	helpStyle := dialog.HelpStyle.Width(contentWidth)
	borderStyle := dialog.BorderStyle.Width(contentWidth + dialog.BoxInsetColumns)

	lines := []string{titleStyle.Render(" Add Node "), "", rowStyle.Render(intro), ""}
	for _, line := range commandLines {
		lines = append(lines, commandStyle.Render(line))
	}
	lines = append(lines, "")
	if m.joinStatus != "" {
		lines = append(lines, rowStyle.Render(m.joinStatus))
	}
	lines = append(lines, helpStyle.Render(help))
	return borderStyle.Render(strings.Join(lines, "\n"))
}

// shellLines lays a shell command out in at most width columns: on one line
// when it fits, otherwise split between words, each line but the last ending
// in a continuation so the lines still run as one command. A word is never
// split, so a line holding one longer than width overflows it.
func shellLines(cmd string, width int) []string {
	if len(cmd) <= width {
		return []string{cmd}
	}
	var lines []string
	line := ""
	for _, word := range strings.Fields(cmd) {
		switch {
		case line == "":
			line = word
		case len(line)+len(word)+3 <= width: // " word", and room for a trailing " \"
			line += " " + word
		default:
			lines = append(lines, line+` \`)
			line = "  " + word
		}
	}
	return append(lines, line)
}
