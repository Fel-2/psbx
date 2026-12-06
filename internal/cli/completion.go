package cli

import (
	"fmt"
	"os"
)

const bashCompletion = `_psbx() {
  local cur cmds agents
  COMPREPLY=()
  cur="${COMP_WORDS[COMP_CWORD]}"
  cmds="run create ls ps exec shell cp port stop start rm prune inspect logs login df doctor images kit secret mcp proxy ca config completion version help"
  if [ "$COMP_CWORD" -eq 1 ]; then
    COMPREPLY=( $(compgen -W "$cmds" -- "$cur") )
    return
  fi
  case "${COMP_WORDS[1]}" in
    exec|shell|inspect|logs|stop|start|rm|login|port)
      COMPREPLY=( $(compgen -W "$(psbx ls -q 2>/dev/null)" -- "$cur") ) ;;
    run|create)
      agents="claude codex gemini copilot opencode shell"
      COMPREPLY=( $(compgen -W "$agents" -- "$cur") ) ;;
    kit)
      COMPREPLY=( $(compgen -W "ls show new path" -- "$cur") ) ;;
    images)
      COMPREPLY=( $(compgen -W "build ls" -- "$cur") ) ;;
    secret)
      COMPREPLY=( $(compgen -W "set ls rm" -- "$cur") ) ;;
    mcp)
      COMPREPLY=( $(compgen -W "ls init enable disable serve snippet" -- "$cur") ) ;;
    completion)
      COMPREPLY=( $(compgen -W "bash zsh fish" -- "$cur") ) ;;
  esac
}
complete -F _psbx psbx
`

const zshCompletion = `#compdef psbx
_psbx() {
  local -a cmds agents
  cmds=(run create ls ps exec shell cp port stop start rm prune inspect logs login df doctor images kit secret mcp proxy ca config completion version help)
  agents=(claude codex gemini copilot opencode shell)
  if (( CURRENT == 2 )); then
    _describe 'command' cmds
    return
  fi
  case $words[2] in
    exec|shell|inspect|logs|stop|start|rm|login|port)
      compadd $(psbx ls -q 2>/dev/null) ;;
    run|create) _describe 'agent' agents ;;
    kit) compadd ls show new path ;;
    images) compadd build ls ;;
    secret) compadd set ls rm ;;
    mcp) compadd ls init enable disable serve snippet ;;
    completion) compadd bash zsh fish ;;
  esac
}
_psbx "$@"
`

const fishCompletion = `complete -c psbx -f
complete -c psbx -n '__fish_use_subcommand' -a 'run create ls ps exec shell cp port stop start rm prune inspect logs login df doctor images kit secret mcp proxy ca config completion version help'
complete -c psbx -n '__fish_seen_subcommand_from exec shell inspect logs stop start rm login port' -a '(psbx ls -q 2>/dev/null)'
complete -c psbx -n '__fish_seen_subcommand_from run create' -a 'claude codex gemini copilot opencode shell'
complete -c psbx -n '__fish_seen_subcommand_from kit' -a 'ls show new path'
complete -c psbx -n '__fish_seen_subcommand_from images' -a 'build ls'
complete -c psbx -n '__fish_seen_subcommand_from secret' -a 'set ls rm'
complete -c psbx -n '__fish_seen_subcommand_from mcp' -a 'ls init enable disable serve snippet'
complete -c psbx -n '__fish_seen_subcommand_from completion' -a 'bash zsh fish'
`

func cmdCompletion(rest []string) error {
	shell := "bash"
	if len(rest) > 0 {
		shell = rest[0]
	}
	switch shell {
	case "bash":
		fmt.Print(bashCompletion)
	case "zsh":
		fmt.Print(zshCompletion)
	case "fish":
		fmt.Print(fishCompletion)
	default:
		return fmt.Errorf("unsupported shell %q (bash, zsh, fish)", shell)
	}
	_ = os.Stdout
	return nil
}
