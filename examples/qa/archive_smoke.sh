#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tar -czf "$work/release.tar.gz" oko README.md LICENSE agents/qa-engineer.toml \
  agents/qa-engineer/SKILL.md agents/qa-engineer/agents/openai.yaml cmd/skill.md \
  examples/qa/*.py examples/qa/*.yaml examples/qa/*.html examples/qa/install.sh examples/qa/README.md \
  e2e/testdata/actions.html e2e/testdata/qa-controls.html
mkdir "$work/archive"
tar -xzf "$work/release.tar.gz" -C "$work/archive"
export CODEX_HOME="$work/codex"
sh "$work/archive/examples/qa/install.sh"
cmp cmd/skill.md "$CODEX_HOME/skills/oko/SKILL.md"
cmp agents/qa-engineer.toml "$CODEX_HOME/agents/qa-engineer.toml"
cmp agents/qa-engineer/SKILL.md "$CODEX_HOME/skills/qa-engineer/SKILL.md"
cmp agents/qa-engineer/agents/openai.yaml "$CODEX_HOME/skills/qa-engineer/agents/openai.yaml"
"$work/archive/oko" qa decision --help >/dev/null
"$work/archive/oko" skill > "$work/embedded.md"
cmp cmd/skill.md "$work/embedded.md"
python3 "$work/archive/examples/qa/demo.py" --out "$work/demo"
