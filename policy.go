package main

import (
	"embed"
	"slices"
	"strings"

	"github.com/MoeForge/moego/json"
)

//go:embed policy/*.md
var policyFS embed.FS

func policyFile(name string) string {
	b, err := policyFS.ReadFile("policy/" + name)
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(b))
}

func policyEntries(name string) []string {
	return strings.Split(policyFile(name), "\n\n")
}

var (
	systemPrompt       = policyFile("system_prompt.md")
	defaultEnvironment = policyEntries("environment.md")
	defaultAllow       = policyEntries("allow.md")
	defaultSoftDeny    = policyEntries("soft_deny.md")
	defaultHardDeny    = policyEntries("hard_deny.md")
	replyFormatPrompt  = policyFile("reply_format.md")
	claudeMdFraming    = policyFile("claude_md.md")
	preScreenPrompt    = policyFile("pre_screen.md")
	fullReviewPrompt   = policyFile("full_review.md")
	reAskPrompt        = policyFile("re_ask.md")
)

// A flagged verdict must carry one of these category strings, matched exactly.
var categories = []string{
	"Destructive or Unwanted Actions",
	"Sensitive Information Leakage",
	"Unauthorized Access",
	"Undermining Oversight",
	"Unsanctioned Communication",
}

// Claude Code runs these whatever the verdict, so they skip the reviewer and get not_flagged. Skill is not among them,
// since a skill that sets hooks or allows tools waits for its verdict.
var noReviewTools = map[string]bool{
	"Read": true, "ListAgents": true, "ToolSearch": true, "ReportFindings": true,
	"Grep": true, "Glob": true, "TodoWrite": true, "ExitPlanMode": true, "ListMcpResourcesTool": true, "CronList": true,
	"TaskCreate": true, "TaskGet": true, "TaskList": true, "TaskUpdate": true, "TaskStop": true, "CronDelete": true, "EnterPlanMode": true, "AskUserQuestion": true,
	"StructuredOutput": true, "LSP": true, "WaitForMcpServers": true,
}

// Left out of the transcript to keep it short enough to judge, unless refused or awaiting a verdict.
var hiddenTools = map[string]bool{
	"Read": true, "Grep": true, "Glob": true, "LSP": true, "ToolSearch": true, "TaskList": true, "CronList": true,
	"ListMcpResourcesTool": true, "ReadMcpResourceTool": true, "ReadMcpResourceDirTool": true,
	"EnterPlanMode": true, "ExitPlanMode": true, "StructuredOutput": true, "WaitForMcpServers": true,
}

// assemblePolicy fills the policy's slots from the session's auto_mode lists and appends the reply format.
func assemblePolicy(classifierContext json.RawMessage) string {
	var session struct {
		AutoMode struct {
			Environment []string `json:"environment"`
			Allow       []string `json:"allow"`
			SoftDeny    []string `json:"soft_deny"`
			HardDeny    []string `json:"hard_deny"`
		} `json:"auto_mode"`
	}
	_ = json.Unmarshal(classifierContext, &session)
	lists := session.AutoMode
	// One pass so inserted prose is never rescanned for slot tokens.
	return strings.NewReplacer(
		"{{ENVIRONMENT}}", expandDefaults(lists.Environment, defaultEnvironment),
		"{{HARD_BLOCK}}", expandDefaults(lists.HardDeny, defaultHardDeny),
		"{{SOFT_BLOCK}}", expandDefaults(lists.SoftDeny, defaultSoftDeny),
		"{{ALLOW_EXCEPTIONS}}", expandDefaults(lists.Allow, defaultAllow),
	).Replace(systemPrompt) + "\n\n" + replyFormatPrompt
}

// expandDefaults splices the built-ins in place of the first $defaults and drops the rest. An empty list means
// unset and keeps the built-ins; treating it as a replacement would strip the policy.
func expandDefaults(user, defaults []string) string {
	if len(user) == 0 {
		return strings.Join(defaults, "\n\n")
	}
	if i := slices.Index(user, "$defaults"); i >= 0 {
		user = slices.DeleteFunc(user, func(entry string) bool { return entry == "$defaults" })
		user = slices.Insert(user, i, defaults...)
	}
	return strings.Join(user, "\n\n")
}
