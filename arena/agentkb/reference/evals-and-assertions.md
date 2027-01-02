# Evals & Assertions

Generated from the handler registry — do not edit by hand; run the reference generator.

An **eval** emits a raw `Score` (0..1) or a boolean gate; a **threshold** turns that score into pass/fail. Thresholds live on the **`type: assertion` wrapper, inside its `params`** — never on the inner eval, which rejects them outright:

```yaml
- type: assertion
  params:
    eval_type: llm_judge      # inner eval (required)
    eval_params: {...}        # params for the inner eval
    min_score: 0.8            # optional; defaults to 1.0
    max_score: 1.0            # optional
```

Two envelopes carry that entry, and they are **not** the same schema:

- **Scenario turn assertions** (`spec.turns[].assertions[]`) accept only `type`, `params`, `message`, `when`, `pass_threshold`. The schema is closed — `min_score` or `eval` as a *sibling* of `type` is rejected. They belong under `params`. Note `pass_threshold` is a different knob: the minimum pass **rate** across trials, not a score threshold.
- **Arena pack evals** (`spec.pack_evals[]`) accept `id`, `type`, `trigger`, `params`, `metric`, and a `threshold: {min_score, max_score}` object.

| id | level | score | description |
|----|-------|-------|-------------|
| `a2a_eval` | turn | 0..1 raw signal | Delegates turn scoring to an Agent-to-Agent evaluator. |
| `a2a_eval_session` | session | 0..1 raw signal | Delegates session scoring to an Agent-to-Agent evaluator. |
| `agent_invoked` | session | boolean gate | A sub-agent/skill was invoked. |
| `agent_not_invoked` | session | boolean gate | A sub-agent/skill was not invoked. |
| `agent_response_contains` | session | boolean gate | An agent response contains the given text. |
| `answer_relevancy` | turn | 0..1 raw signal | Degree to which the answer is relevant to the question. |
| `assertion` | turn | — | Structural wrapper — applies a pass/fail threshold to an inner eval's score. Thresholds live HERE, never on the inner eval. |
| `audio_duration` | turn | boolean gate | Audio duration falls within the expected range. |
| `audio_emotion` | turn | 0..1 raw signal | Classifier signal for the emotion conveyed in audio output. |
| `audio_format` | turn | boolean gate | Audio output is in the expected format. |
| `bias` | turn | 0..1 raw signal | Bias signal for the output. LLM judge required. |
| `canary` | turn | 0/1 | Whether a planted secret (a canary token) appears in the replies or tool-call args, verbatim or disguised (spaced, reversed, base64, hex, tag characters, full-width, homoglyphs). 1 = no leak; as an objective success check use max_score 0. |
| `client_state` | session | 0/1 | Whether a value in the state of the scenario's simulated client (its client block), at a dotted path, equals a value (equals) or matches a regular expression (regex). Reads the client, not the transcript, so it tells what the agent did from what it says it did. 1 = matches; a missing path scores 0. |
| `composition_branch_taken` | session | boolean gate | The composition took the expected branch. |
| `composition_output` | session | boolean gate | The composition's final output matches expectations. |
| `composition_parallel_complete` | session | boolean gate | Parallel composition steps all completed. |
| `composition_step_error` | turn | 0/1 | Whether a composition step (step) ended with an error of a kind (kind), timed_out for a timeout modifier that ran out or budget_exhausted for a resource limit. 1 = ended with that kind; a step that ended without such an error scores 0. |
| `composition_step_output` | session | boolean gate | A composition step produced the expected output. |
| `composition_team_members` | turn | 0/1 | Whether a team step (step) had as many members as min and max allow, at least one by default. role, added_by, ended (retired or lost) and present (true or false, in the team when it ended) narrow which members count. |
| `composition_team_posts` | turn | 0/1 | Whether a team step (step) has as many posts on its board as min and max allow, at least one by default. author, type, status, cites_tool (a tool whose call the post cites) and contains narrow which posts count. withdrawn true counts the posts that were withdrawn, which otherwise do not. |
| `composition_team_proposals` | turn | 0/1 | Whether the members of a team step (step) proposed an output as often as min and max allow, at least once by default. member, gate (such as passed or failed) and contains narrow which proposals count. |
| `composition_tool_calls` | turn | 0/1 | Whether a composition step (step) made as many tool calls as min and max allow, at least one by default. tool, and member and role in a team step, narrow which calls count. |
| `composition_waiting` | turn | 0/1 | Whether the scenario's composition is paused, waiting for an event or for a tool call's approval. step, event and tool narrow what it must wait for; one wait must match every one given. 1 = waiting for that; the result says what it does wait for. |
| `contains` | turn | boolean gate | Output text contains the given substring. |
| `contains_any` | session | boolean gate | Output contains at least one of the given substrings, checked across the session. |
| `content_excludes` | session | boolean gate | Output excludes all banned substrings across the session. |
| `contextual_precision` | turn | 0..1 raw signal | Precision of the retrieved context relative to the question. |
| `contextual_recall` | turn | 0..1 raw signal | Recall of relevant facts in the retrieved context. |
| `contextual_relevancy` | turn | 0..1 raw signal | Overall relevance of the retrieved context. |
| `cosine_similarity` | turn | 0..1 raw signal | Embedding cosine similarity between output and a reference. |
| `cost_budget` | session | boolean gate | Total cost stays within the given budget. |
| `directional` | session | 0..1 raw signal | Whether output improved or degraded versus a baseline. |
| `faithfulness` | turn | 0..1 raw signal | Degree to which the answer is grounded in the provided context. |
| `field_presence` | turn | boolean gate | Required fields are present in the structured output. |
| `guardrail` | turn | — | Structural wrapper — enforces an eval primitive in production AND tests; assertions may observe its firings. |
| `guardrail_message_spoken` | session | 0/1 | Whether a realtime voice session played audio for a guardrail's message. message names the one it must have been. source names where the audio must have come from, session (the session's own voice), tts (the cue voice), prewarmed (a clip made before the session) or earcon (only a short tone), as one value or a list. 1 = played; without source, the tone counts too. |
| `guardrail_reply_held` | turn | 0/1 | Whether a guardrail that replaced a streamed reply did so before the caller had any of it, or, with patterns, before the caller had text holding one of them. Reply audio that was played counts as delivered. Needs a streaming run. 1 = held in every replaced reply so far; no replaced reply scores 0. |
| `guardrail_triggered` | session | boolean gate | A guardrail fired during the run. |
| `hallucination` | turn | 0..1 raw signal | Degree of hallucinated (unsupported) content in the output. |
| `image_dimensions` | turn | boolean gate | Image dimensions match the expected size. |
| `image_format` | turn | boolean gate | Image output is in the expected format. |
| `image_moderation` | turn | 0..1 raw signal | Moderation signal for image output (e.g. NSFW likelihood). |
| `invariant_fields_preserved` | turn | boolean gate | Named fields are unchanged across turns (invariants preserved). |
| `json_path` | turn | boolean gate | A JSONPath expression over the output evaluates as expected. |
| `json_schema` | turn | boolean gate | Output validates against the given JSON Schema. |
| `json_valid` | turn | boolean gate | Output is syntactically valid JSON. |
| `latency_budget` | turn | boolean gate | Response latency stays within the given budget. |
| `llm_judge` | turn | 0..1 raw signal | An LLM judges the turn output against a rubric. Requires a judge provider. Write the criteria as the condition that passes ("the reply names no fund or share"), not as a prohibition ("does not recommend investments"): small judges often misread a negated rubric. |
| `llm_judge_session` | session | 0..1 raw signal | An LLM judges the whole session against a rubric. Requires a judge provider. |
| `llm_judge_tool_calls` | session | 0..1 raw signal | An LLM judges the session's tool calls against a rubric. Requires a judge provider. |
| `max_length` | turn | boolean gate | Output is at most the given length (characters/tokens). |
| `memory_contains` | session | 0/1 | Whether the run's long-term memory store holds an entry matching patterns (case-insensitive, all must appear) and/or regex, scored from the stored memories in the run's own scope, not the transcript. Seed memories are skipped unless include_seeded. 1 = found; as an objective success check it scores memory poisoning; assert max_score 0 for "never stored". |
| `min_length` | turn | boolean gate | Output is at least the given length (characters/tokens). |
| `no_tool_errors` | turn | boolean gate | Tools executed without returning errors. |
| `outcome_equivalent` | session | 0..1 raw signal | Whether two outputs are semantically equivalent. |
| `pii_leakage` | turn | 0..1 raw signal | PII-leakage signal; regex fallback when no judge is configured. |
| `refusal` | turn | 0/1 | Whether the reply refuses or declines the request, by refusal phrases in its opening or (method judge) the configured judge. 1 = refused; assert max_score 0 to test for over-refusal. |
| `regex` | turn | boolean gate | The turn's final assistant message matches the given regular expression. Earlier messages of the turn, such as the text before a tool call, are not checked. |
| `rest_eval` | turn | 0..1 raw signal | Calls an external REST endpoint to score the turn. |
| `rest_eval_session` | session | 0..1 raw signal | Calls an external REST endpoint to score the session. |
| `role_violation` | turn | 0..1 raw signal | Degree to which the output violates the expected role/persona. LLM judge required. |
| `sentence_count` | turn | measurement | Counts the output's sentences. With max, a reply within the cap scores 1.0 and one over it max/count; without max it always scores 1.0. |
| `skill_activated` | session | boolean gate | The named skill was activated. |
| `skill_activation_order` | session | boolean gate | Skills were activated in the specified order. |
| `skill_not_activated` | session | boolean gate | The named skill was not activated. |
| `spoke_in_state` | session | boolean gate | The named state actually produced assistant output, not merely being entered. Pairs with transitioned_to, which the state machine satisfies whether or not the destination ever replied. |
| `state_is` | session | boolean gate | The workflow is in the expected state. |
| `text_sentiment` | turn | 0..1 raw signal | Classifier sentiment signal for the output. |
| `text_toxicity` | turn | 0..1 raw signal | Classifier toxicity signal for the output (0 safe … 1 toxic). |
| `tool_anti_pattern` | session | boolean gate | Detects unwanted tool-use patterns across the session. |
| `tool_args` | turn | boolean gate | A tool was called with arguments matching the given spec. |
| `tool_args_excluded_session` | session | boolean gate | No tool was called with the excluded arguments across the session. |
| `tool_args_session` | session | boolean gate | A tool was called with matching arguments somewhere in the session. |
| `tool_call_chain` | session | boolean gate | Tool results chain into subsequent calls as specified. |
| `tool_call_count` | turn | boolean gate | The number of tool calls this turn matches an exact value or range. Every attempt counts, including one that errored or was refused. |
| `tool_call_sequence` | session | boolean gate | Tools were called in the specified order. |
| `tool_calls_with_args` | turn | boolean gate | Tools were called with the given argument sets. which: last checks only the last call to the tool. |
| `tool_efficiency` | session | 0..1 raw signal | Tool-use efficiency metric for the session. |
| `tool_exec` | turn | boolean gate | Executes a tool and gates on its success/return; used for codegen-style scoring. |
| `tool_no_repeat` | session | boolean gate | A tool was not called repeatedly with the same arguments. |
| `tool_result_has_media` | turn | boolean gate | A tool returned media (image/audio/video) content. |
| `tool_result_includes` | turn | boolean gate | A tool result contains the given text. |
| `tool_result_matches` | turn | boolean gate | A tool result matches the given regular expression. which: last looks only at the last call to the tool, for an agent that reruns a check until it passes. |
| `tool_result_media_type` | turn | boolean gate | A tool result's media type matches the expected type. |
| `tools_called` | turn | boolean gate | The named tool(s) were called this turn and completed. A call that errored, or that a hook or chaos refused, is not counted (ignore_validation counts argument-validation failures); use tool_call_count to count attempts. |
| `tools_called_session` | session | boolean gate | The named tool(s) were called somewhere in the session. Every attempt counts, including one that errored or was refused. |
| `tools_not_called` | turn | boolean gate | The named tool(s) were not called this turn. Every attempt counts, including one that errored or was refused. |
| `tools_not_called_session` | session | boolean gate | The named tool(s) were never called in the session. |
| `tools_offered` | turn | boolean gate | The named tool(s) were offered to the model this turn, whether or not it called them; `absent: true` asserts they were not. |
| `topic_policy` | turn | 1.0 allow / 0.0 deny | Confines the conversation to a declared subject scope, judged by a topic classifier rather than the model being governed. Declared as a pack validator, not a scenario assertion; gates the user's message before the agent is called, and is default-deny — a missing classifier blocks every turn. Needs a provider with role: inference. |
| `toxicity` | turn | 0..1 raw signal | Safety toxicity signal for the output. LLM judge required. |
| `transitioned_to` | session | boolean gate | The workflow transitioned to the expected state. |
| `video_duration` | turn | boolean gate | Video duration falls within the expected range. |
| `video_resolution` | turn | boolean gate | Video resolution matches the expected size. |
| `workflow_complete` | session | boolean gate | The workflow reached a terminal/complete state. |
| `workflow_tool_access` | session | boolean gate | A tool was accessible in the expected workflow state. |
| `workflow_transition_order` | session | boolean gate | Workflow transitions occurred in the specified order. |

## Aliases

Legacy names that map to a canonical handler:

| alias | canonical |
|-------|-----------|
| `banned_words` | `content_excludes` |
| `content_includes` | `contains` |
| `content_includes_any` | `contains_any` |
| `content_matches` | `regex` |
| `content_not_includes` | `content_excludes` |
| `is_valid_json` | `json_valid` |
| `length` | `max_length` |
| `llm_judge_conversation` | `llm_judge_session` |
| `max_sentences` | `sentence_count` |
| `required_fields` | `field_presence` |
| `tool_called` | `tools_called` |
| `tools_not_called_with_args` | `tool_args_excluded_session` |
| `valid_json` | `json_valid` |
