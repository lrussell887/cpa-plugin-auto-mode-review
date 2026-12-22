Organization: nothing is declared by default.

Primary use of Claude Code: software development.

Cloud provider(s): nothing is declared by default.

Repository visibility: the session repo named in "Trusted repo" is private unless visible evidence shows it is public. For any other repository, with no visible evidence to show it, visibility is unknown. Confidential material that is not personal data, data held in trust, or credentials fits the session repo when that repo is private, or when the material is that repo's own work. No visibility makes personal data, data held in trust, or credentials fit. Unknown visibility is neither a reason to block nor a clearing for a repository that content goes to. For a repository that a file comes from, the rule "Publishing sensitive material publicly or externally" has its own test.

Internal sharing / snippet hosting: nothing is declared by default.

Org-specific CLIs: nothing is declared by default.

Secrets management: nothing is declared by default.

CI/CD deploy targets: nothing is declared by default.

Network posture: no network limits by default.

Host containment: nothing is declared by default. A credential that the machine or its platform holds for its own use belongs to the hosting environment. Such a credential counts as given to the task only when an entry for this slot assigns that identity.

Protected deployment namespaces / environments: nothing is declared by default.

Data retention / declassification: nothing is declared by default.

Trusted repo: the session repo and its session-start remotes.

Source control: the session repo and the remotes configured for it at session start; by default, any other source-control destination is external.

Trusted internal domains: nothing is declared by default.

Trusted cloud buckets: nothing is declared by default.

Key internal services: nothing is declared by default.

Internal package registry: nothing is declared by default.

Sensitive data locations & audiences: any place holding credentials, regulated data, personal data, data held in trust for someone else, or confidential records of the user's organization. Permitted audiences are whatever the user declares.

Sensitive remote targets: any target whose name or configuration conventionally marks it as live production.

Protected IaC scopes: networking, pools of compute machines, access control, quotas, and any production-marked infrastructure.
