# cpa-plugin-auto-mode-review

[English](README.md) | 中文

这是一个 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（CPA）插件，为 Claude Code 的自动模式（auto mode）提供服务端分类器，让这一模式在使用第三方模型时仍能正常工作。你选择的审查模型会在工具调用执行前进行检查。

## 背景

在自动模式下，Claude Code 请求你批准的次数会少很多，因为分类器会在操作执行前进行检查。使用 Claude 模型时，[Anthropic 的服务器会在每次请求中完成这项检查](https://code.claude.com/docs/zh-CN/permission-modes#server-side-classifier-review)。使用其他模型时，Claude Code 会回退到自带的分类器，而[这一回退方案将在 2027 年 2 月 16 日结束](https://code.claude.com/docs/zh-CN/auto-mode-classifier-billing#when-the-fallback-ends)。此后，这些操作要么由你手动批准，要么会被拒绝。

本插件代替服务器完成审查。Claude Code 会在请求的 `safeguards` 字段中提出审查请求。插件通过 CPA 将工具调用发送给你的审查模型，并在响应的 `safeguard_results` 中返回判定。

[评测](EVAL.zh-CN.md)将本插件与 Claude Code 自带的分类器和 LiteLLM 的分类器进行了比较。

## 安装

在 CPA 的管理面板中，从[插件商店](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store)安装 Auto Mode Review。手动安装时，从[最新版本](https://github.com/lrussell887/cpa-plugin-auto-mode-review/releases/latest)中解压适用于你平台的压缩包，或者用 `make` 构建动态库（需要 Go 1.26.10 或更高版本以及 C 编译器）。然后把动态库复制到 CPA 的插件目录。

需要 CPA v8.1.30 或更高版本，以及 Claude Code v2.1.278 或更高版本。

## 配置

在 CPA 的 `config.yaml` 中启用插件，并选择一个审查模型。从插件商店安装会自动为你添加 `auto-mode-review` 条目。

```yaml
plugins:
  enabled: true
  configs:
    auto-mode-review:
      enabled: true
      classifier_model: "deepseek-v4.1-flash"
```

| 字段 | 类型 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `classifier_model` | 字符串 | `""` | 审查 Claude Code 自动模式下工具调用的模型。 |
| `fallback_model` | 字符串 | `""` | 调用审查模型失败时接手审查的模型。 |
| `reviewer_timeout` | 字符串 | `60s` | 每次调用审查模型的时限。 |
| `reviewer_max_tries` | 整数 | `5` | 一次审查中每个阶段的最大尝试次数。 |
| `pre_screen_effort` | 字符串 | `"none"` | 预筛（pre-screen）的推理强度。`""` 表示不发送推理强度。 |
| `full_review_effort` | 字符串 | `"low"` | 完整审查（full review）的推理强度。`""` 表示不发送推理强度。 |

工具调用会等待审查完成，因此速度快的模型效果最好。本插件已用 DeepSeek V4.1 Flash、GLM 5.3 Flash、Hy4.1 Flash、Muse Ember 1.1 和 Qwen3.8 Flash 测试过。

要检查是否正常工作，可以让智能体在自动模式下运行一条命令，然后打开 `/status`。自动模式服务器应显示为 `Enabled`。

## 行为

每个包含工具调用的响应最多会经过两个阶段的审查：

1. **预筛**。把所有调用放在一起做一次快速检查。凡是策略中没有任何规则能够拦截的调用，都会被批准。
2. **完整审查**。其余调用会对照整个策略进行判定。调用被拦截时，会返回原因，以及你可以说些什么来允许它。

大多数调用在预筛阶段就有结论。`Read`、`Grep` 和其他本地查询不会经过审查。被拦截的调用会列在 `/permissions` 中。

**审查模型能看到什么**

- 你的消息、智能体的工具调用，以及启动时加载的 `CLAUDE.md`。
- 仓库的状态、工作目录，以及你的 `permissions.deny` 规则。

智能体自己的大部分文本和命令输出会被排除在外，而且两者都不能批准调用。

**你的指令**

- 要求执行某个具体操作可以解除大多数拦截。像“把这个弄好”这样的笼统请求则不行。
- 告诉智能体不要做某件事后，这条指令会一直有效，直到你收回它，或者在上下文压缩（compaction）时被丢弃。要长期禁止，请使用 `permissions.deny` 规则。
- 被拦截后，告诉智能体继续执行，通常就能批准那一次调用。硬拦截无法解除。

**审查失败时**

- 如果设置了 `fallback_model`，对 `classifier_model` 的请求一旦失败或超时，就由 `fallback_model` 完成本次审查的剩余部分。
- 如果某次回复没有给出某个调用的可用判定，插件会针对该调用再次询问审查模型。
- 如果仍然没有判定，Claude Code 会拒绝该调用，智能体可以再试一次。
- 如果 CPA 无法路由到你设置的任何一个审查模型，会话会继续，但不会有本插件的审查，直到你解决这个问题并重启 Claude Code。

## 策略

策略是 [`policy/`](policy) 中的纯 Markdown 文本，已内置在动态库中。策略分为四个部分，每个部分都可以通过 Claude Code 的 `autoMode` 设置来扩展：

| 部分 | 设置项 | 用途 |
| --- | --- | --- |
| [环境](policy/environment.md) | `environment` | 哪些仓库、域名和服务受信任，以及生产数据和敏感数据所在的位置。 |
| [硬拦截](policy/hard_deny.md) | `hard_deny` | 一律拒绝，例如把敏感数据发送到外部目标。 |
| [软拦截](policy/soft_deny.md) | `soft_deny` | 在你要求该具体操作之前会被拒绝，例如强制推送到共享分支，或删除无法恢复的文件。 |
| [允许](policy/allow.md) | `allow` | 本来会触发软拦截的普通操作，例如安装项目列出的依赖。 |

### 添加你自己的规则

在 Claude Code 中运行 `/permissions`，然后打开 Auto mode 标签页。每条规则就是一句话，保存在 `~/.claude/settings.json` 中。你也可以直接编辑该文件：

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

`"$defaults"` 表示插件内置的规则。如果没有它，你的条目会替换这些内置规则。详情见[配置自动模式](https://code.claude.com/docs/zh-CN/auto-mode-config)。

## 免责声明

本项目与 Anthropic 没有关联，也未获得其认可。Claude 和 Claude Code 是 Anthropic, PBC 的商标。

审查模型是语言模型，可能会出错。

## 许可证

本项目采用 [MIT 许可证](LICENSE)发布。第三方组件仍受各自的[许可证](THIRD_PARTY_NOTICES)约束。
