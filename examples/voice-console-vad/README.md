# Voice Console — VAD (composed) mode

> **Status: experimental** — voice runs inside the interactive hub console
> (`promptarena chat --voice`). Speech detection, transcription, turn-by-turn
> conversation and barge-in all work. The rough edge is acoustic: on open
> speakers the mic hears the agent, so use headphones or `--echo-guard` — see
> Requirements below.

Talk to a plain **text** agent (an OpenAI model here; swap for Claude, etc.) by voice.
The console records the mic until silence (voice-activity detection),
transcribes it (STT), sends a normal text turn, then speaks the reply (TTS).
Evals, guardrails, and conversation history work exactly as for typed text.

## Run

```bash
# Voice is built into promptarena; install PortAudio to use it (see voice docs)

export OPENAI_API_KEY=sk-...     # the agent and speech-to-text
export CARTESIA_API_KEY=...    # TTS

# Run from this directory
../../bin/promptarena chat --voice \
  --voice-stt openai-stt \
  --voice-output-voice agent-voice \
  --config config.arena.yaml
```

Speak naturally; pause to let VAD end your turn. Press `q` or `Ctrl-C` to exit.

## Requirements

- PortAudio installed at runtime (`brew install portaudio` on macOS).
- `OPENAI_API_KEY` — the agent (`gpt-6-luna`) and speech-to-text (`gpt-transcribe`) use it.
- `CARTESIA_API_KEY` — TTS.
  To use a Claude agent instead, swap `providers/openai.provider.yaml` for a
  `type: claude` provider and export `ANTHROPIC_API_KEY` (STT still needs `OPENAI_API_KEY`).
- **Headphones** — the mic stays open the whole session. For laptop speakers add
  `--echo-guard` (best-effort; headphones are cleaner).

## Flags

- `--voice-stt openai-stt` — the `role: stt` provider id used to transcribe the mic.
- `--voice-output-voice agent-voice` — a `voices:` binding **id** (not a raw vendor
  voice name); the binding maps it to the `cartesia-tts` provider.

## How it works

`openai` is the only `role: llm` provider, so the console selects it and —
because it does not support streaming audio — uses **VAD mode**:
`mic → VAD → STT → text turn → TTS → speaker`. The `openai-stt` (role stt) and
`cartesia-tts` (role tts) providers are routed by their roles, not treated as agents.
