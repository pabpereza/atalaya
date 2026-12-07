# Policy for proof of concept P1. The decision depends on the tool ARGUMENTS,
# which agentgateway's built-in CEL authorization cannot see.
package atalaya.tools

import rego.v1

default decision := {"action": "deny", "rule": "default-deny"}

decision := {"action": "allow", "rule": "status-is-read-only"} if {
	input.tool == "get_status"
}

# Purging recent logs destroys evidence: only allow keeping at least 7 days.
decision := {"action": "allow", "rule": "purge-keeps-a-week"} if {
	input.tool == "purge_logs"
	input.arguments.days >= 7
}

decision := {"action": "deny", "rule": "purge-too-recent"} if {
	input.tool == "purge_logs"
	input.arguments.days < 7
}

# Restarting is allowed, but a person has to approve it first.
decision := {"action": "approve", "rule": "restart-needs-approval"} if {
	input.tool == "restart_service"
}
