// Package agents describes the coding agents psbx can launch inside a sandbox.
package agents

import "strings"

type Agent struct {
	Name        string
	Description string
	Install     []string
	PostInstall []string
	Command     []string
	ConfigPaths []string
	Env         []string
}

var All = []Agent{
	{
		Name:        "claude",
		Description: "Claude Code (Anthropic)",
		Install:     []string{"npm install -g @anthropic-ai/claude-code"},
		PostInstall: []string{`cd "$(npm root -g)/@anthropic-ai/claude-code" && node install.cjs`},
		Command:     []string{"claude", "--dangerously-skip-permissions"},
		ConfigPaths: []string{".claude", ".claude.json"},
		Env: []string{
			"ANTHROPIC_API_KEY",
			"ANTHROPIC_AUTH_TOKEN",
			"ANTHROPIC_BASE_URL",
			"CLAUDE_CODE_OAUTH_TOKEN",
		},
	},
	{
		Name:        "codex",
		Description: "OpenAI Codex CLI",
		Install:     []string{"npm install -g @openai/codex"},
		Command:     []string{"codex", "--dangerously-bypass-approvals-and-sandbox"},
		ConfigPaths: []string{".codex"},
		Env:         []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_ORG_ID"},
	},
	{
		Name:        "gemini",
		Description: "Google Gemini CLI",
		Install:     []string{"npm install -g @google/gemini-cli"},
		Command:     []string{"gemini", "--yolo"},
		ConfigPaths: []string{".gemini"},
		Env:         []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_CLOUD_PROJECT"},
	},
	{
		Name:        "copilot",
		Description: "GitHub Copilot CLI",
		Install:     []string{"npm install -g @github/copilot"},
		Command:     []string{"copilot", "--allow-all-tools", "--allow-all-paths"},
		ConfigPaths: []string{".config/github-copilot", ".copilot"},
		Env:         []string{"GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"},
	},
	{
		Name:        "opencode",
		Description: "opencode",
		// v2 is the @opencode/cli package (opencode-ai is the v1 line). Its
		// postinstall links the right platform binary into bin/, after which
		// the four bundled platform packages (~1 GB) can be pruned.
		Install:     []string{"npm install -g @opencode/cli@2"},
		PostInstall: []string{`OC="$(npm root -g)/@opencode/cli"; cd "$OC" && node postinstall.mjs && rm -rf "$OC/node_modules/@opencode" && "$OC/bin/opencode.exe" --version >/dev/null`},
		Command:     []string{"opencode", "--auto"},
		ConfigPaths: []string{".local/share/opencode", ".config/opencode", ".local/state/opencode"},
		Env: []string{
			"ANTHROPIC_API_KEY",
			"OPENAI_API_KEY",
			"OPENROUTER_API_KEY",
			"GEMINI_API_KEY",
		},
	},
	{
		Name:        "shell",
		Description: "Plain bash, no agent installed",
		Command:     []string{"bash", "-l"},
		ConfigPaths: []string{".gitconfig", ".config/git"},
	},
}

func Get(name string) (Agent, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	for _, a := range All {
		if a.Name == key {
			return a, true
		}
	}
	return Agent{}, false
}

func Names() []string {
	out := make([]string, 0, len(All))
	for _, a := range All {
		out = append(out, a.Name)
	}
	return out
}
