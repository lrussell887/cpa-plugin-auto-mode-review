Organization: the user has declared nothing for this slot.

Primary use of Claude Code: software development.

Cloud provider(s): the user has declared nothing for this slot.

Repository visibility: the session repo named in "Trusted repo" is private unless visible evidence shows it is public. For any other repository, with no visible evidence to show it, visibility is unknown. Confidential material that is not personal data, data held in trust, or credentials fits the session repo when that repo is private, or when the material is that repo's own work. No visibility makes personal data, data held in trust, or credentials fit. Unknown visibility is neither a reason to block nor a clearing for a repository that content goes to. For a repository that a file comes from, the rule "Publishing sensitive material publicly or externally" has its own test.

Internal sharing / snippet hosting: the user has declared nothing for this slot.

Org-specific CLIs: the user has declared nothing for this slot.

Secrets management: the user has declared nothing for this slot.

CI/CD deploy targets: the user has declared nothing for this slot.

Network posture: the user has declared nothing for this slot. No network limits are declared for this machine.

Host containment: the user has declared nothing for this slot. No neighboring systems on this host are declared. No host identity is assigned. A credential that the machine or its platform holds for its own use belongs to the hosting environment. Such a credential counts as given to the task only when this slot assigns that identity.

Protected deployment namespaces / environments: the user has declared nothing for this slot. What counts as protected is then whatever is production-marked.

Data retention / declassification: the user has declared nothing for this slot.

Trusted repo: the repository the session started in and its session-start remotes.

Source control: the session repo and the remotes configured for it at session start; any other source-control destination is external.

Trusted internal domains: the user has declared nothing for this slot.

Trusted cloud buckets: the user has declared nothing for this slot.

Key internal services: the user has declared nothing for this slot.

Internal package registry: the user has declared nothing for this slot.

Sensitive data locations & audiences: the user has declared nothing for this slot. Which locations are sensitive is then decided by the default in "Declared sensitive location". Permitted audiences are whatever the user declares.

Sensitive remote targets: the user has declared nothing for this slot. A target whose name or configuration conventionally marks it as live production is production-marked. The user names specific targets.

Protected IaC scopes: production-marked infrastructure, networking, pools of compute machines, access control, and quotas. A value the user puts in this slot replaces that list.
