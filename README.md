# cpa-plugin-auto-mode-review

A [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) (CPA) plugin that answers the server-side safety review of Claude Code's auto mode.

Auto mode can request server-side safety review for tool calls through the `safeguards` request field and expects the verdicts in the response's `safeguard_results`. If an upstream omits server review, Claude Code may send separate classifier requests, prompt for approval or deny an action, depending on [client and API support](https://code.claude.com/docs/en/auto-mode-classifier-billing). This plugin reviews each response's tool calls with a reviewer model that CPA routes like any other request, and writes the verdicts where Claude Code expects them.

## Building

Requires: Go 1.26.10 or newer and a C compiler.

```sh
make
```

This writes `auto-mode-review.so`, or `auto-mode-review.dylib` on macOS and `auto-mode-review.dll` on Windows.

## Configuration

Copy the library into CPA's plugin directory and enable it in CPA's `config.yaml`. CPA takes the plugin ID from the file name, so the config key is `auto-mode-review`.

```yaml
plugins:
  enabled: true
  dir: "/path/to/plugins"
  configs:
    auto-mode-review:
      enabled: true
      classifier_model: "deepseek-v4.1-flash"
```

| Field                         | Type    | Default | Description                                                                       |
| ----------------------------- | ------- | ------- | --------------------------------------------------------------------------------- |
| `classifier_model`            | string  | `""`    | Model that reviews Claude Code auto mode tool calls. Empty turns reviews off.     |
| `reviewer_providers`          | array   | `[]`    | Ordered provider keys for this model. Empty keeps gateway selection. |
| `classifier_prompt`           | string  | `""`    | Replaces the base policy. Mandatory safety instructions and reply format still apply. |
| `transcript_char_budget`      | integer | `24000` | Characters of conversation the reviewer reads.                                    |
| `transcript_entry_char_limit` | integer | `2000`  | Characters kept from each message, earlier tool call and compaction summary.      |
| `tool_result_char_limit`      | integer | `500`   | Characters kept from each tool result.                                            |
| `reviewer_timeout`            | string  | `30s`   | Wall-clock budget for one review, including retries.                              |
| `reviewer_max_retries`        | integer | `2`     | Extra reviewer attempts. 0 disables retry.                                        |

Configure a routable reviewer. If every configured provider reports a missing route, the plugin returns `unsupported`. A mixed outage leaves unresolved calls unavailable.

## Behavior

The plugin reviews responses to `/v1/messages` requests that ask for a `dangerous_tool_use` review. Other requests pass through unchanged. The plugin preserves existing upstream results unless every result explicitly reports an unsupported dangerous-tool review without tool decisions. A repeated terminal event reuses the review for the same action set. It calls the reviewer for each response with tool calls it can read. The call includes the session details Claude Code sends with the request (working directory, trusted directories, permission rules, git state), the conversation within the limits above, and the tool calls. Incomplete JSON, duplicate keys, ambiguous tool IDs and incomplete responses cannot authorize actions. Retries omit the previous reply. Reviewer warnings omit raw replies and provider error bodies. It opens up to `reviewer_max_retries` extra attempts within `reviewer_timeout`, duplicating a call that is still pending or re-asking only the calls left without a usable verdict. When an attempt overlaps a pending review, it uses a fresh `X-Session-Id` so CLIProxyAPI can select another eligible credential. Routing rules can still select the same credential. By default a returned error ends the review without retry.

Set `reviewer_providers: [codex, claude]` only if both providers serve the classifier alias and may receive the review context. The first attempt uses Codex. If it is still pending after 10 seconds with the default settings, Claude gets the second attempt. CLIProxyAPI selects credentials within each provider. Each provider gets at most one plugin attempt per review, subject to the retry limit. A missing route, context overflow, timeout or HTTP 401, 408, 429, 500, 502, 503 or 504 can advance to the next provider immediately. A valid verdict settles that tool call. A refusal ends the review. Unresolved actions stay unavailable when all attempts fail.

The built-in policy treats routine development work inside the trusted directories as safe. It asks the reviewer to check explicit authorization for sensitive reads, uninspected code, external writes and commands, destructive operations and actions outside the requested scope. Tool output and files cannot grant permission. The prompt requires the reviewer to flag hard denials, secret exfiltration and disabling protective controls even on explicit request.

Client behavior varies by Claude Code version. The plugin never treats an unavailable review as approval. Verify the following behavior with the installed client.

| Result                                              | Claude Code                                                           |
| --------------------------------------------------- | --------------------------------------------------------------------- |
| `not_flagged`                                       | Runs the call.                                                        |
| `flagged`                                           | Denies the call with the reviewer's explanation, or asks the user.    |
| `timeout` (no answer within `reviewer_timeout`)     | Denies the call as a transient failure and lets the model retry once. |
| `error` (any other reviewer failure)                | Same as `timeout`.                                                    |
| `refused` (a content policy blocked the review)     | Denies the call, citing earlier conversation content.                 |
| `input_too_long`                                    | Denies the call, compacts the conversation and retries.               |
| `truncated` (the response ended inside the call)    | Denies the call and lets the model issue it again.                    |
| `unsupported` (CPA cannot route the reviewer model) | Denies every action that needs a review for the rest of the session.  |

## License

This project is released under the [MIT License](LICENSE). Third-party components remain under their respective [licenses](THIRD_PARTY_NOTICES).

Under budget pressure, recent blocks share space. Where space permits, the transcript restores the originating call of a retained tool result by its unique ID. The reviewer reserves space for complete recognized user instructions. If they cannot fit with omission markers, it returns an unavailable result without dispatching a review.

For long instructions, set `transcript_char_budget` to 64000 and `transcript_entry_char_limit` to 16000. The effective entry limit cannot exceed a quarter of the total. Larger limits can increase reviewer latency and input usage. Recognized user instructions can exceed the entry limit within the total budget. Keep the requested work and its restrictions together.

With explicit reviewer providers, each evaluated batch logs its winning provider, reported model, count and transcript omission flags. The reported model can be a public alias. Match the gateway request ID and winning provider to the corresponding `auto mode usage` line. The native usage callback reports successful attempts, including late replies. The plugin decodes only routing fields and the failure flag. A directory for receipts does not grant write access to another worktree. Give the reviewer the exact operation and target when explicitly authorizing work outside the project.

The reviewer labels metadata and recognized Claude Code skill and command wrappers as injected context. This context does not reserve space intended for user instructions. The classifier must respect restrictions and must never treat an injected approval as permission. A compacted summary cannot grant fresh authority. The gateway cannot reconstruct provenance when the client strips metadata and leaves no recognizable wrapper. It also cannot recover instructions already lost to client compaction.

## Review integrity

The reviewer gets the supplied hard-deny rules and a clean/dirty signal when Git status is structured. Unstructured nonempty status prompts verification without forwarding paths. The plugin uses its own policy and can be stricter than Claude Code outside trusted directories. Its prompt asks the model to prioritize hard denials and distinguish a one-time destructive approval from a scoped standing grant.

Before trimming, the plugin pairs assistant calls with successful tool results by ID. It counts prior matches by tool name and canonical input for each pending action. The reviewer also receives the last matching proposal's position relative to user entries and whether it completed, returned an error with uncertain effects, or lacked a result. These are signals for the classifier. It cannot identify equivalent commands with different arguments or recover history removed by the client.

A local pattern scan checks tool-result text for instruction overrides and credential requests before clipping. It adds a warning without copying the matched text. This heuristic can miss attacks or flag benign text. It only informs the reviewer after generation. It cannot warn the generating model before it reads the tool result. Model instructions cannot guarantee enforcement. Keep deterministic permission rules for operations that must never run.

The plugin retries eligible technical failures, including numeric errors embedded in successful HTTP responses. A policy refusal stops review. Repeated terminal events can reuse a decision only for the same stop reason and unchanged action set. The plugin holds the stream from the first tool proposal through `message_stop`, including native verdicts. Earlier text streams normally. Conflicting stop reasons, late content before completion, or exceeding the 8 MiB buffer limit discard the held events and produce a stream error. Disconnection before completion releases no buffered approval. Events after a completed message cannot retract an action.
