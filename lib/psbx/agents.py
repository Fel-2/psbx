from dataclasses import dataclass, field


@dataclass
class Agent:
    name: str
    description: str
    install: list
    command: list
    config_paths: list = field(default_factory=list)
    env: list = field(default_factory=list)
    needs_node: bool = True


AGENTS = {
    "claude": Agent(
        name="claude",
        description="Claude Code (Anthropic)",
        install=["npm install -g @anthropic-ai/claude-code"],
        command=["claude", "--dangerously-skip-permissions"],
        config_paths=[".claude", ".claude.json"],
        env=[
            "ANTHROPIC_API_KEY",
            "ANTHROPIC_AUTH_TOKEN",
            "ANTHROPIC_BASE_URL",
            "CLAUDE_CODE_OAUTH_TOKEN",
        ],
    ),
    "codex": Agent(
        name="codex",
        description="OpenAI Codex CLI",
        install=["npm install -g @openai/codex"],
        command=["codex", "--dangerously-bypass-approvals-and-sandbox"],
        config_paths=[".codex"],
        env=["OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_ORG_ID"],
    ),
    "gemini": Agent(
        name="gemini",
        description="Google Gemini CLI",
        install=["npm install -g @google/gemini-cli"],
        command=["gemini", "--yolo"],
        config_paths=[".gemini"],
        env=["GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_CLOUD_PROJECT"],
    ),
    "copilot": Agent(
        name="copilot",
        description="GitHub Copilot CLI",
        install=["npm install -g @github/copilot"],
        command=["copilot", "--allow-all-tools", "--allow-all-paths"],
        config_paths=[".config/github-copilot", ".copilot"],
        env=["GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"],
    ),
    "opencode": Agent(
        name="opencode",
        description="opencode",
        install=["npm install -g opencode-ai"],
        command=["opencode"],
        config_paths=[".local/share/opencode", ".config/opencode", ".local/state/opencode"],
        env=[
            "ANTHROPIC_API_KEY",
            "OPENAI_API_KEY",
            "OPENROUTER_API_KEY",
            "GEMINI_API_KEY",
        ],
    ),
    "shell": Agent(
        name="shell",
        description="Plain bash, no agent installed",
        install=[],
        command=["bash", "-l"],
        config_paths=[".gitconfig", ".config/git"],
        env=[],
        needs_node=False,
    ),
}


def get_agent(name):
    key = (name or "").strip().lower()
    if key not in AGENTS:
        return None
    return AGENTS[key]


def agent_names():
    return sorted(AGENTS)
