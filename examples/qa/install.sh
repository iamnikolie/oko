#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
home=${CODEX_HOME:-"$HOME/.codex"}
mkdir -p "$home/agents" "$home/skills/qa-engineer/agents" "$home/skills/oko"
cp agents/qa-engineer.toml "$home/agents/qa-engineer.toml"
cp agents/qa-engineer/SKILL.md "$home/skills/qa-engineer/SKILL.md"
cp agents/qa-engineer/agents/openai.yaml "$home/skills/qa-engineer/agents/openai.yaml"
cp cmd/skill.md "$home/skills/oko/SKILL.md"
