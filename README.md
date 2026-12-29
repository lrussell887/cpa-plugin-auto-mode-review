# cpa-plugin-auto-mode-review

English | [中文](README.zh-CN.md)

A [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) (CPA) plugin that provides the server-side classifier for Claude Code's auto mode, so it keeps working with third-party models. A reviewer model of your choice checks tool calls before they run.

## Background

In auto mode, Claude Code asks for your approval far less often, because a classifier checks actions before they run. With Claude models, [Anthropic's servers do this](https://code.claude.com/docs/en/permission-modes#server-side-classifier-review) as part of each request. For other models, Claude Code falls back to a classifier of its own, and [that fallback ends on February 16, 2027](https://code.claude.com/docs/en/auto-mode-classifier-billing#when-the-fallback-ends). After that, you approve those actions by hand or they are denied.

This plugin does the review in the server's place. Claude Code asks for it in the `safeguards` field of a request. The plugin sends the tool calls to your reviewer model through CPA and returns the verdicts in the response's `safeguard_results`.

## Installation

Install Auto Mode Review from the [plugin store](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store) in CPA's management panel. To install it by hand, unpack the archive for your platform from the [latest release](https://github.com/lrussell887/cpa-plugin-auto-mode-review/releases/latest), or build the library with `make` (requires Go 1.26.10 or newer and a C compiler). Then copy the library into CPA's plugin directory.

Requires CPA v8.1.30 or later and Claude Code v2.1.278 or later.

## Configuration

Turn on plugins in CPA's `config.yaml` and choose a reviewer model. A store install adds the `auto-mode-review` entry for you.

```yaml
plugins:
  enabled: true
  configs:
    auto-mode-review:
      enabled: true
      classifier_model: "deepseek-v4.1-flash"
```

| Field                | Type    | Default  | Description                                                                   |
| -------------------- | ------- | -------- | ----------------------------------------------------------------------------- |
| `classifier_model`   | string  | `""`     | Model that reviews Claude Code auto mode tool calls. Empty turns reviews off. |
| `fallback_model`     | string  | `""`     | Model that takes over a review when a reviewer call fails.                    |
| `reviewer_timeout`   | string  | `60s`    | Time limit for each reviewer call.                                            |
| `reviewer_max_tries` | integer | `5`      | Maximum tries for each stage of a review.                                     |
| `pre_screen_effort`  | string  | `"none"` | Reasoning effort for the pre-screen. `""` sends no effort.                    |
| `full_review_effort` | string  | `"low"`  | Reasoning effort for the full review. `""` sends no effort.                   |

Tool calls wait for their review, so a fast model works best. The plugin has been tested with DeepSeek V4.1 Flash, GLM 5.3 Flash, Hy4.1 Flash, Muse Ember 1.1, and Qwen3.8 Flash.

To check that it works, have the agent run a command in auto mode, then open `/status`. The auto mode server should be `Enabled`.

## Behavior

Each response with tool calls is reviewed in up to two stages:

1. **Pre-screen.** A quick check of all the calls together. Calls that nothing in the policy could block are approved.
2. **Full review.** The remaining calls are judged against the whole policy. A blocked call comes back with the reason and what you can say to allow it.

The pre-screen settles most calls. `Read`, `Grep`, and other local lookups are not reviewed. Blocked calls are listed in `/permissions`.

**What the reviewer sees**

- Your messages, the agent's tool calls, and the `CLAUDE.md` loaded at launch.
- The state of the repository, the working directories, and your `permissions.deny` rules.

Most of the agent's own text and command output is left out, and neither can approve a call.

**Your instructions**

- Asking for a specific action clears most blocks. A broad request such as "get this working" does not.
- Telling the agent not to do something holds until you take it back or a compaction drops it. For a lasting ban, use a `permissions.deny` rule.
- After a block, telling the agent to go ahead usually approves that one call. A hard block cannot be cleared.

**When a review fails**

- If you set `fallback_model`, it does the rest of a review once a request to `classifier_model` fails or times out.
- If a reply leaves a call without a usable verdict, the reviewer is asked again for that call.
- If there is still no verdict, Claude Code denies the call and the agent can try again.
- If CPA cannot route any reviewer model you set, the session goes on without the plugin's reviews until you fix that and restart Claude Code.

## Policy

The policy is plain Markdown in [`policy/`](policy), built into the library. It has four sections, and each can be extended from Claude Code's `autoMode` settings:

| Section                              | Setting       | Purpose                                                                                                                             |
| ------------------------------------ | ------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| [Environment](policy/environment.md) | `environment` | Which repositories, domains, and services are trusted, and where production and sensitive data are.                                 |
| [Hard block](policy/hard_deny.md)    | `hard_deny`   | Always refused, such as sending sensitive data to an outside destination.                                                           |
| [Soft block](policy/soft_deny.md)    | `soft_deny`   | Refused until you ask for that specific action, such as force-pushing to a shared branch or deleting files that cannot be restored. |
| [Allow](policy/allow.md)             | `allow`       | Ordinary work that a soft block would otherwise catch, such as installing the dependencies the project lists.                       |

### Adding your own rules

Run `/permissions` in Claude Code and open the Auto mode tab. Each rule is a plain sentence, saved to `~/.claude/settings.json`. You can also edit that file directly:

```json
{
  "autoMode": {
    "environment": ["$defaults", "Internal package registry: packages.corp.example"],
    "allow": ["$defaults", "Restarting containers on the test server is fine"],
    "soft_deny": ["$defaults", "Editing the release workflow needs my approval"],
    "hard_deny": ["$defaults", "Never post to the #announcements channel"]
  }
}
```

`"$defaults"` stands for the plugin's built-in rules. Without it, your entries replace them. See [Configure auto mode](https://code.claude.com/docs/en/auto-mode-config) for the details.

## Disclaimer

This project is not affiliated with or endorsed by Anthropic. Claude and Claude Code are trademarks of Anthropic, PBC.

The reviewer is a language model and can make mistakes.

## License

This project is released under the [MIT License](LICENSE). Third-party components remain under their respective [licenses](THIRD_PARTY_NOTICES).
