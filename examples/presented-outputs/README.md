# Presented Outputs Example

A data analyst whose tool produces a file for the user: `plot_chart` draws a
bar chart and presents it as `q1-sales.png`. The file is stored in the run's
media storage, and the conversation keeps only a reference to it.

## What This Shows

- **Presented outputs.** The `plot_chart` tool returns a small JSON result to the model and presents a file to the user. The file is metadata on the tool result: a storage reference, the filename, the MIME type and the size. The model is never shown the file's bytes, and the tool result text does not mention the file.
- **`mock_outputs` with `file`.** The mock tool names a real asset, `assets/q1-sales.png`. On each run, Arena stores it in the media storage under `out/media` and presents it by reference.
- **Checks on presented files.** `tool_result_has_media` counts presented files by media type, with `min_count`. `tool_result_media_type` matches MIME type and filename, with `filename_pattern`.
- **The model's reply.** A `content_excludes` check fails the run if the model invents a link or a path to the chart. Models sometimes do this when they know a file exists but have no URL for it.

## Providers

| Provider | Needs |
|---|---|
| `mock-analyst` | Nothing: canned replies from `mock-responses.yaml` |
| `openai-mini` | `OPENAI_API_KEY` |
| `claude-haiku` | `ANTHROPIC_API_KEY` |
| `gemini-flash-lite` | `GEMINI_API_KEY` |

## Running

```bash
# From this directory, without an API key:
../../bin/promptarena run --ci --provider mock-analyst

# Against real models (the scenario is one short turn):
../../bin/promptarena run --ci --provider openai-mini,claude-haiku,gemini-flash-lite
```

Each run writes its results to `out/`. The presented chart is stored under
`out/media/`, and each run's JSON result has the file on the `plot_chart` tool
result:

```json
"outputs": [
  {
    "id": "<storage reference>",
    "filename": "q1-sales.png",
    "mime_type": "image/png",
    "size_bytes": 1204
  }
]
```

## How `mock_outputs` Works

```yaml
mode: mock
mock_result:
  status: plotted
  points: 3
mock_outputs:
  - file: assets/q1-sales.png
```

`mock_result` is what the model receives. Each `mock_outputs` entry is a file the tool presents:

- **`file`:** a path relative to the config directory. The file is stored on every run, and the output's ID is the store's reference to it. The filename defaults to the file's base name. The MIME type comes from the extension, or from the file's content if the extension doesn't say. The size is the stored byte count.
- **`id`:** use it instead of `file` to present a reference the host already holds, given with `filename`, `mime_type` and `size_bytes`. An entry sets exactly one of `id` and `file`.

A real tool presents its files the same way. It stores the file in the
host's media storage itself, and returns each file's reference, name, type and
size with its result.
