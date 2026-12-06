package cli

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"psbx/internal/podman"
	"psbx/internal/sandbox"
)

const (
	ansiClear  = "\033[H\033[2J"
	ansiHome   = "\033[H"
	ansiClearE = "\033[J"
	ansiInvert = "\033[7m"
	ansiReset  = "\033[0m"
	ansiHide   = "\033[?25l"
	ansiShow   = "\033[?25h"
)

func stty(args ...string) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	_ = cmd.Run()
}

func drawTUI(p *podman.Podman, selected int) ([]sandbox.Row, error) {
	rows, err := sandbox.List(p)
	if err != nil {
		return nil, err
	}
	if selected >= len(rows) {
		selected = len(rows) - 1
	}
	if selected < 0 {
		selected = 0
	}
	var b strings.Builder
	b.WriteString(ansiHome)
	b.WriteString("psbx — sandboxes" + ansiClearE + "\r\n\r\n")
	if len(rows) == 0 {
		b.WriteString("  no sandboxes. press q to quit.\r\n")
	}
	for i, row := range rows {
		marker := "  "
		if i == selected {
			marker = ansiInvert + "> "
		}
		line := fmt.Sprintf("%-18s %-10s %-10s %4s vCPU %5sM  %s",
			row.Name, row.Agent, row.Status, row.CPUs, row.RAM, row.Workspace)
		b.WriteString(marker + line)
		if i == selected {
			b.WriteString(ansiReset)
		}
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n")
	b.WriteString("  ↑/↓ select   enter attach   s start   x stop   d delete   r refresh   q quit\r\n")
	fmt.Print(b.String())
	return rows, nil
}

// cmdTUI is a minimal dashboard: no dependencies, just ANSI and raw mode.
func cmdTUI(a *Args) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	_ = a
	if st, err := os.Stdin.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("psbx tui needs an interactive terminal")
	}
	stty("-echo", "raw")
	defer func() {
		stty("sane")
		fmt.Print(ansiShow + ansiReset)
	}()
	fmt.Print(ansiHide)
	defer fmt.Print(ansiClear)

	selected := 0
	buf := make([]byte, 3)
	for {
		rows, err := drawTUI(p, selected)
		if err != nil {
			return err
		}
		n, err := os.Stdin.Read(buf[:1])
		if err != nil || n == 0 {
			return nil
		}
		switch buf[0] {
		case 'q', 3:
			return nil
		case 'j':
			selected++
		case 'k':
			selected--
		case 'r':
		case 27:
			if _, err := os.Stdin.Read(buf[:2]); err != nil {
				return nil
			}
			if buf[0] == '[' {
				switch buf[1] {
				case 'A':
					selected--
				case 'B':
					selected++
				}
			}
		case '\r', '\n':
			if len(rows) == 0 {
				continue
			}
			stty("sane")
			fmt.Print(ansiShow + ansiReset + ansiClear)
			_ = p.Attach("psbx-" + rows[selected].Name)
			stty("-echo", "raw")
			fmt.Print(ansiHide)
		case 's':
			if len(rows) > 0 {
				_ = sandbox.Start(p, rows[selected].Name)
			}
		case 'x':
			if len(rows) > 0 {
				_ = sandbox.Stop(p, rows[selected].Name)
			}
		case 'd':
			if len(rows) > 0 {
				_ = sandbox.Remove(p, rows[selected].Name)
			}
		}
		if selected < 0 {
			selected = 0
		}
	}
}
