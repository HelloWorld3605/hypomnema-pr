#!/bin/sh
# One-time migration helper for the secretary Routines (issue #1814).
#
# The control plane now ships the triage and brief Routines and their prompts with each release and keeps them up to
# date on startup while preserving owner edits (internal/controlplane/secretary). Run this script once as the owner
# (`hypomnema whoami` says owner) to migrate legacy thu-ky/filters.json and thu-ky/new-messages.json from a Bot's
# folder into the control plane database, and optionally bind and resume the brief Routine's chat.
#
#   deploy/thu-ky/setup.sh [--bot <name or id>] [--brief-chat <chat id>]
#
# --bot           the Bot whose legacy files are migrated and whose brief Routine is updated (default: the main Bot).
# --brief-chat    the Hypomnema chat of the owner's Lark chat with that Bot, where the brief is told and answered;
#                 sets the brief Routine's chat and resumes it.
set -eu

bot=""
brief_chat=""

while [ $# -gt 0 ]; do
  case "$1" in
    --bot) bot=$2; shift 2 ;;
    --brief-chat) brief_chat=$2; shift 2 ;;
    *) echo "usage: $0 [--bot <name or id>] [--brief-chat <chat id>]" >&2; exit 2 ;;
  esac
done

# Migrate dropChats (into owner chat-read choices), filter overrides (into inbox_triage_settings), and
# thu-ky/new-messages.json (into inbox_triage_state). Safe to run again; stops on unlisted accounts or unknown IDs.
if [ -n "$bot" ]; then
  hypomnema inbox settings migrate --bot "$bot"
else
  hypomnema inbox settings migrate
fi

# Optionally bind the brief Routine to the owner's Lark chat and resume it.
if [ -n "$brief_chat" ]; then
  if [ -n "$bot" ]; then
    brief_out=$(hypomnema routines set brief --bot "$bot" --chat "$brief_chat")
  else
    brief_out=$(hypomnema routines set brief --chat "$brief_chat")
  fi
  printf '%s\n' "$brief_out"
  brief_id=$(printf '%s\n' "$brief_out" | awk 'NR==1 { print $1 }')
  if [ -n "$brief_id" ]; then
    hypomnema routines resume "$brief_id"
  fi
else
  echo "Tip: pass --brief-chat <chat id> to set the brief Routine's chat and resume it (README.md)."
fi

if [ -n "$bot" ]; then
  hypomnema routines list --bot "$bot"
else
  hypomnema routines list
fi
