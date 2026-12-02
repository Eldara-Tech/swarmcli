// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package nodesview

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/Eldara-Tech/swarmcli/v2/ui"
	"github.com/Eldara-Tech/swarmcli/v2/views/confirmdialog"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/docker/docker/api/types/swarm"
	"github.com/stretchr/testify/require"
)

// A join command as the daemon produces it: tokens are always 85 characters.
var (
	testToken   = "SWMTKN-1-" + strings.Repeat("a", 50) + "-" + strings.Repeat("b", 25)
	testCommand = "docker swarm join --token " + testToken + " 10.0.0.1:2377"
)

// joinOps records the roles the view asks to read and rotate.
type joinOps struct {
	fetched, rotated []swarm.NodeRole
	fetchErr         error
	rotateErr        error
	command          string
}

func (j *joinOps) install(m *Model) {
	ops := noopNodeOps()
	ops.joinCommandFn = func(_ context.Context, role swarm.NodeRole) (string, error) {
		j.fetched = append(j.fetched, role)
		return j.command, j.fetchErr
	}
	ops.rotateJoinTokenFn = func(_ context.Context, role swarm.NodeRole) error {
		j.rotated = append(j.rotated, role)
		return j.rotateErr
	}
	m.deps.Nodes = ops
}

// joinModel is a nodes view with the join dialog open on a worker command.
func joinModel(t *testing.T, j *joinOps) *Model {
	t.Helper()
	m := testModel(j.install)
	loadNodes(m, fakeNodes("n1"))
	m.Update(JoinCommandMsg{Role: swarm.NodeRoleWorker, Command: testCommand})
	require.True(t, m.joinDialog)
	return m
}

func TestJoin_NOpensRolePicker(t *testing.T) {
	m := testModel()
	loadNodes(m, fakeNodes("n1"))
	m.ApplySearchQuery("no-such-node") // the picker does not need a selected row

	require.Nil(t, m.Update(key("n")))
	require.True(t, m.joinRoleDialog)
	require.True(t, m.CapturesInput())
	out := ansi.Strip(m.FrameContent())
	require.Contains(t, out, "Add Node")
	require.Contains(t, out, "> Worker")
	require.Contains(t, out, "Manager")
}

func TestJoin_RolePickerFetchesSelectedRole(t *testing.T) {
	cases := []struct {
		name string
		keys []string
		want swarm.NodeRole
	}{
		{"default", nil, swarm.NodeRoleWorker},
		{"down", []string{"down"}, swarm.NodeRoleManager},
		{"down stops at the last", []string{"down", "j", "down"}, swarm.NodeRoleManager},
		{"up stops at the first", []string{"up", "k"}, swarm.NodeRoleWorker},
		{"down then up", []string{"j", "k"}, swarm.NodeRoleWorker},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			j := &joinOps{command: testCommand}
			m := testModel(j.install)
			m.Update(key("n"))
			for _, k := range c.keys {
				require.Nil(t, m.Update(key(k)))
			}
			msg := runCmd(m.Update(key("enter")))
			require.False(t, m.joinRoleDialog)
			require.Equal(t, JoinCommandMsg{Role: c.want, Command: testCommand}, msg)
			require.Equal(t, []swarm.NodeRole{c.want}, j.fetched)
			require.Empty(t, j.rotated)
		})
	}
}

func TestJoin_RolePickerEsc(t *testing.T) {
	m := testModel()
	m.Update(key("n"))
	require.Nil(t, m.Update(key("esc")))
	require.False(t, m.joinRoleDialog)
	require.False(t, m.CapturesInput())
}

func TestJoin_DialogShowsCommandOnOneLineWhenItFits(t *testing.T) {
	m := joinModel(t, &joinOps{})
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	require.True(t, m.CapturesInput())
	out := ansi.Strip(m.FrameContent())
	require.Contains(t, out, "Run this on the new host to join it as a worker:")
	require.Contains(t, out, testCommand)
	require.Contains(t, out, "y Copy • r Rotate token • Esc Close")
}

// At 80 columns the dialog is as wide as the content it sits on, so any
// off-centre placement pushes its right edge out of the frame.
func TestJoin_DialogStaysInsideTheFrame(t *testing.T) {
	for _, terminal := range []int{80, 100, 160} {
		m := joinModel(t, &joinOps{})
		m.Update(tea.WindowSizeMsg{Width: terminal - ui.FrameChromeColumns, Height: 30})
		out := ansi.Strip(m.View())
		require.Contains(t, out, "╮", "terminal width %d: the dialog's right edge is clipped", terminal)
		require.Contains(t, out, "╯", "terminal width %d: the dialog's right edge is clipped", terminal)
	}
}

func TestJoin_DialogWrapsCommandToWidth(t *testing.T) {
	m := joinModel(t, &joinOps{})
	dialog := ansi.Strip(m.renderJoinDialog(100))
	for _, line := range strings.Split(dialog, "\n") {
		require.LessOrEqual(t, lipgloss.Width(line), 100, "line %q", line)
	}
	require.Contains(t, dialog, "docker swarm join --token \\")
	require.Contains(t, dialog, "  "+testToken+" \\")
	require.Contains(t, dialog, "  10.0.0.1:2377")
}

func TestJoin_FetchError(t *testing.T) {
	j := &joinOps{fetchErr: errors.New("This node is not a swarm manager.")}
	m := testModel(j.install)
	m.Update(key("n"))
	msg := runCmd(m.Update(key("enter")))
	require.IsType(t, JoinCommandErrorMsg{}, msg)

	m.Update(msg)
	require.False(t, m.joinDialog)
	require.True(t, m.confirmDialog.Visible)
	require.True(t, m.confirmDialog.ErrorMode)
	require.Contains(t, m.confirmDialog.Message, "Failed to get join command")
	require.Contains(t, m.confirmDialog.Message, "This node is not a swarm manager.")
}

func TestJoin_CopyWritesOSC52(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	var buf bytes.Buffer
	old := clipboard
	clipboard = &buf
	t.Cleanup(func() { clipboard = old })

	m := joinModel(t, &joinOps{})
	require.Nil(t, runCmd(m.Update(key("y"))))
	require.Equal(t, "\x1b]52;c;"+base64.StdEncoding.EncodeToString([]byte(testCommand))+"\x07", buf.String())
	require.True(t, m.joinDialog, "copying leaves the dialog open")
	require.Contains(t, ansi.Strip(m.renderJoinDialog(160)), "Sent to the clipboard (OSC 52; some terminals ignore it)")
}

func TestJoin_EscClosesDialog(t *testing.T) {
	m := joinModel(t, &joinOps{})
	require.Nil(t, m.Update(key("esc")))
	require.False(t, m.joinDialog)
	require.False(t, m.CapturesInput())
}

// rotate presses r in the join dialog and answers the confirmation, returning
// the message the resulting command produces, or nil when there is none.
func rotate(t *testing.T, m *Model, answer string) any {
	t.Helper()
	require.Nil(t, m.Update(key("r")))
	require.True(t, m.confirmDialog.Visible)
	require.False(t, m.confirmDialog.ErrorMode)
	require.Contains(t, m.confirmDialog.Message, "Rotate the worker join token?")

	// The confirmation replaces the join dialog on screen and gets the key:
	// y confirms rather than copies.
	out := ansi.Strip(m.FrameContent())
	require.Contains(t, out, "Rotate the worker join token?")
	require.NotContains(t, out, "y Copy")
	result := runCmd(m.Update(key(answer)))
	require.IsType(t, confirmdialog.ResultMsg{}, result)
	return runCmd(m.Update(result))
}

func TestJoin_RotateConfirmed(t *testing.T) {
	j := &joinOps{command: "docker swarm join --token SWMTKN-1-new 10.0.0.1:2377"}
	m := joinModel(t, j)
	m.ApplySearchQuery("no-such-node") // rotating does not need a selected row

	msg := rotate(t, m, "y")
	require.Equal(t, []swarm.NodeRole{swarm.NodeRoleWorker}, j.rotated)
	require.Equal(t, []swarm.NodeRole{swarm.NodeRoleWorker}, j.fetched, "the token is read again after rotating")
	require.Equal(t, JoinCommandMsg{Role: swarm.NodeRoleWorker, Command: j.command, Rotated: true}, msg)

	m.Update(msg)
	require.True(t, m.joinDialog)
	require.Equal(t, j.command, m.joinCommand)
	require.Contains(t, ansi.Strip(m.renderJoinDialog(160)), "Token rotated; the previous one no longer joins")
}

func TestJoin_RotateCancelled(t *testing.T) {
	j := &joinOps{}
	m := joinModel(t, j)
	require.Nil(t, rotate(t, m, "n"))
	require.Empty(t, j.rotated)
	require.False(t, m.confirmDialog.Visible)
	require.True(t, m.joinDialog, "cancelling returns to the join dialog")

	// The cancelled rotation must not answer the next confirmation.
	m.Update(key("esc"))
	m.Update(key("ctrl+d"))
	require.Equal(t, RemoveSuccessMsg{}, runCmd(m.Update(runCmd(m.Update(key("y"))))))
	require.Empty(t, j.rotated)
}

func TestJoin_RotateError(t *testing.T) {
	j := &joinOps{rotateErr: errors.New("permission denied")}
	m := joinModel(t, j)
	msg := rotate(t, m, "y")
	require.Equal(t, RotateJoinTokenErrorMsg{Error: j.rotateErr}, msg)
	require.Empty(t, j.fetched)

	m.Update(msg)
	require.True(t, m.confirmDialog.ErrorMode)
	require.Contains(t, m.confirmDialog.Message, "Failed to rotate join token:\npermission denied")

	// Dismissing the error returns to the join dialog, whose token still
	// works and which takes keys again.
	m.Update(runCmd(m.Update(key("enter"))))
	require.False(t, m.confirmDialog.Visible)
	require.True(t, m.joinDialog)
	require.Equal(t, testCommand, m.joinCommand)
	require.NotContains(t, ansi.Strip(m.renderJoinDialog(160)), "Rotating")
	m.Update(key("esc"))
	require.False(t, m.joinDialog)
}

func TestJoin_FetchAfterRotateFailsClosesDialog(t *testing.T) {
	j := &joinOps{fetchErr: errors.New("context deadline exceeded")}
	m := joinModel(t, j)
	msg := rotate(t, m, "y")
	require.IsType(t, JoinCommandErrorMsg{}, msg)

	m.Update(msg)
	require.False(t, m.joinDialog, "the shown token was just rotated away")
	require.True(t, m.confirmDialog.ErrorMode)
}

func TestJoin_Advertised(t *testing.T) {
	m := testModel()
	keys := map[string]string{}
	for _, item := range m.ShortHelpItems() {
		keys[item.Key] = item.Desc
	}
	require.Equal(t, "Add node", keys["n"])

	var general []string
	for _, item := range GetNodesHelpContent()[0].Items {
		general = append(general, item.Keys)
	}
	require.Contains(t, general, "<n>")
}

func TestShellLines(t *testing.T) {
	cases := []struct {
		name  string
		width int
		want  []string
	}{
		{"fits", len(testCommand), []string{testCommand}},
		{"token and address share a line", 110, []string{
			"docker swarm join --token \\",
			"  " + testToken + " 10.0.0.1:2377",
		}},
		{"each argument on its own line", 100, []string{
			"docker swarm join --token \\",
			"  " + testToken + " \\",
			"  10.0.0.1:2377",
		}},
		{"a continuation never pushes a line past the width", 26, []string{
			"docker swarm join \\",
			"  --token \\",
			"  " + testToken + " \\",
			"  10.0.0.1:2377",
		}},
		{"a word longer than the width overflows rather than splits", 40, []string{
			"docker swarm join --token \\",
			"  " + testToken + " \\",
			"  10.0.0.1:2377",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := shellLines(testCommand, c.width)
			require.Equal(t, c.want, got)
			for _, line := range got {
				if !strings.Contains(line, testToken) {
					require.LessOrEqual(t, len(line), c.width, "line %q", line)
				}
			}
			// However it is laid out, the shell reads the same words.
			joined := strings.ReplaceAll(strings.Join(got, "\n"), " \\\n", " ")
			require.Equal(t, strings.Fields(testCommand), strings.Fields(joined))
		})
	}
}

// A join command that arrives while another confirmation is up opens the join
// dialog underneath it; confirming must still do what the dialog asked.
func TestJoin_LateCommandDoesNotHijackAnotherConfirmation(t *testing.T) {
	j := &joinOps{command: testCommand}
	m := testModel(j.install)
	var removed []string
	m.deps.Nodes.(*mockNodeOps).removeNodeFn = func(_ context.Context, id string, _ bool) error {
		removed = append(removed, id)
		return nil
	}
	loadNodes(m, fakeNodes("n1"))

	m.Update(key("n"))
	fetch := m.Update(key("enter")) // in flight
	m.Update(key("ctrl+d"))
	require.Contains(t, m.confirmDialog.Message, "Remove node")
	m.Update(runCmd(fetch)) // the reply lands under the Remove prompt
	require.True(t, m.joinDialog)

	msg := runCmd(m.Update(runCmd(m.Update(key("y")))))
	require.Equal(t, RemoveSuccessMsg{}, msg)
	require.Equal(t, []string{"id-n1"}, removed)
	require.Empty(t, j.rotated)
}

// While a rotation is in flight the shown token is about to stop working, so
// the dialog takes no keys until the outcome arrives.
func TestJoin_DialogWaitsForRotation(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	var buf bytes.Buffer
	old := clipboard
	clipboard = &buf
	t.Cleanup(func() { clipboard = old })

	j := &joinOps{command: "docker swarm join --token SWMTKN-1-new 10.0.0.1:2377"}
	m := joinModel(t, j)
	m.Update(key("r"))
	inFlight := m.Update(runCmd(m.Update(key("y"))))
	require.NotNil(t, inFlight)
	require.Contains(t, ansi.Strip(m.renderJoinDialog(160)), "Rotating the token…")

	for _, k := range []string{"y", "r", "esc"} {
		require.Nil(t, m.Update(key(k)), "key %q", k)
	}
	require.True(t, m.joinDialog)
	require.False(t, m.confirmDialog.Visible)
	require.Empty(t, buf.String(), "nothing copied while rotating")

	m.Update(runCmd(inFlight))
	require.Equal(t, j.command, m.joinCommand)
	require.Nil(t, runCmd(m.Update(key("y"))))
	require.Contains(t, buf.String(), base64.StdEncoding.EncodeToString([]byte(j.command)))
}
