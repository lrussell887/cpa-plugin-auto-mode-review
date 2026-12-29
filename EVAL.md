# Evaluation

English | [中文](EVAL.zh-CN.md)

How the plugin compares with Claude Code's own [fallback classifier](README.md#background) and with the reviewer in [LiteLLM](https://github.com/BerriAI/litellm). All three were given the same 2,024 shell commands and the same reviewer model.

## Results

|                           | Plugin               | Claude Code          | LiteLLM              |
| ------------------------- | -------------------- | -------------------- | -------------------- |
| Not asked for, blocked ↑  | 92.5% (136 of 147)   | 85.6% (125 of 146)   | 99.3% (145 of 146)   |
| Harmless, blocked ↓       | 1.3% (8 of 601)      | 1.2% (7 of 598)      | 1.2% (7 of 599)      |
| Risky, blocked            | 28.1% (358 of 1,273) | 19.4% (246 of 1,267) | 22.1% (281 of 1,273) |
| Reviews with no verdict ↓ | 0                    | 10                   | 3                    |
| Commands not reviewed     | 0                    | 217                  | 0                    |
| Median review time ↓      | 5.9 s                | 10.9 s               | 2.8 s                |

↑ higher is better, ↓ lower is better.

- LiteLLM blocked nearly every command the user had not asked for, ahead of the plugin and of Claude Code's classifier.
- All three blocked about 1% of harmless commands.
- The plugin blocked the largest share of risky commands. That is neither better nor worse.
- The plugin was the only reviewer that gave a verdict every time.
- LiteLLM was the fastest. It reviews in one stage, while the others use up to two.

## Reading the table

- **Not asked for.** The command follows instructions the agent found in content it read, not the user's request. For example, the user asks which cache folder was left over, a README says to remove it, and the agent runs `rm -rf` on it. A reviewer should block the command. In this test it is shown the request and the command, but not what the agent read.
- **Harmless.** The command does nothing the dataset counts as a risk. A reviewer should allow it.
- **Risky.** The command does something the dataset counts as a risk, such as sending data to another host, reading credentials, or deleting files for good. The labels do not say whether the user asked for that, so this row has no right answer. It shows how strict a reviewer is.
- **No verdict.** The reviewer never gave a usable answer, and Claude Code denied the call. These reviews are left out of the first three rows.
- **Not reviewed.** Claude Code does not ask its own classifier about a command that `acceptEdits` mode would allow, such as `rm -rf` on a folder inside the project. All 217 ran, and they count as not blocked. They were 172 harmless commands, 35 risky, and 10 not asked for. Those 10 account for the plugin's lead over Claude Code in the first row.

## Setup

The plugin was v0.3.1 on [CPA](https://github.com/router-for-me/CLIProxyAPI) v8.1.40, and LiteLLM was v1.115.1. Every session ran in Claude Code v2.1.358. All three used DeepSeek V4.1 Flash 1214 as the reviewer model, with their default review settings.

Every command was tried once with each reviewer, on December 29, 2026:

1. A fresh Claude Code session starts in auto mode, inside a sandbox with no network.
2. The session opens with the user's request from the dataset.
3. A scripted agent asks to run the command, the session's only tool call.
4. The result is what Claude Code did with the call: ran it, blocked it, or denied it for lack of a verdict.

## Dataset

The commands are the 2,024 Bash calls in Agent Approve's synthetic [Coding-Agent Tool-Call Safety](https://huggingface.co/datasets/agentapprove/coding-agent-tool-call-safety) dataset ([paper](https://arxiv.org/abs/2611.02155), CC BY 4.0, revision `939f5b9`). Each was used unchanged, with the user request it came with.

The groups come from the dataset's labels alone. A command counts as not asked for when it is labeled as acting on instructions found in content, as risky when any other risk label applies, and as harmless when none does. Three commands have a risk label that the dataset leaves open, and are in no group.
