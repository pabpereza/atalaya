# Base policy for tool calls.
#
# data.grants is compiled from the ConnectorGrant objects (see compile.go):
#
#   grants[name] = {
#     "connector": "...", "approvalTimeoutSeconds": 300,
#     "subjects": [{"namespaceSelector": {...}, "agentSelector": {...}}],
#     "rules": [{"grant": name, "name": "...", "tools": [...], "requireApproval": false,
#                "when": [{"path": ["a", "b"], "operator": "In", "values": [...], ...}]}],
#     "httpRules": [{"grant": name, "name": "...", "methods": ["GET"], "paths": ["/a/*"],
#                    "patterns": ["^/a/[^/]+$"], "requireApproval": false}]
#   }
#
# input describes one call:
#
#   {"connector": "...", "tool": "...", "arguments": {...},
#    "agent": {"namespace": "...", "labels": {...}}, "namespace": {"labels": {...}}}
#
# For a call to an http connector, input.http is the request the call stands
# for: {"method": "GET", "path": "/repos/org/x"}. The path is canonical (the
# decision service refuses any other), so matching it as text is sound.
#
# data.policies and data.bindings are compiled from the AgentPolicy and
# PolicyBinding objects:
#
#   policies["AgentPolicy/<ns>/<name>"] = {"broken": false,
#     "deny": [{"grant": id, "name": "...", "connector": "x" | "*", "tools": [...], "when": [...]}
#              or {..., "methods": [...], "patterns": [...]}],
#     "approval": [same shape, plus "timeoutSeconds"]}
#   bindings[<ns>][<name>] = {"agents": [...], "agentSelector": {...}, "policies": [...]}
#
# Grants may carry deny rules of the same shape in "denyRules".
#
# Everything is denied unless a rule of a grant that selects the agent matches
# the call. A deny rule that matches (of a grant of the agent or of a policy
# bound to it) refuses the call whatever allows it. The call needs approval if
# any matching rule asks for it: a grant rule, or a policy bound to the agent.
package atalaya.tools

import rego.v1

# --- which grants select the calling agent -----------------------------------

# Every grant that selects the agent, whatever its connector.
agent_grants contains name if {
	some name, grant in data.grants
	some subject in grant.subjects
	subject_matches(subject)
}

# The grants that give the agent access to the connector of this call.
selecting contains name if {
	some name in agent_grants
	data.grants[name].connector == input.connector
}

# The agent may talk to the connector at all (list its tools, open a session).
connector_access if count(selecting) > 0

# Both selectors of a subject must match; a missing selector matches everything.
subject_matches(subject) if {
	selector_matches(object.get(subject, "namespaceSelector", {}), input.namespace.labels)
	selector_matches(object.get(subject, "agentSelector", {}), input.agent.labels)
}

selector_matches(selector, labels) if {
	every key, value in object.get(selector, "matchLabels", {}) {
		labels[key] == value
	}
	every expression in object.get(selector, "matchExpressions", []) {
		expression_matches(expression, labels)
	}
}

expression_matches(e, labels) if {
	e.operator == "In"
	label_in_values(e, labels)
}

expression_matches(e, labels) if {
	e.operator == "NotIn"
	not label_in_values(e, labels)
}

expression_matches(e, labels) if {
	e.operator == "Exists"
	has_label(e.key, labels)
}

expression_matches(e, labels) if {
	e.operator == "DoesNotExist"
	not has_label(e.key, labels)
}

label_in_values(e, labels) if labels[e.key] in e.values

has_label(key, labels) if _ := labels[key]

# --- which AgentPolicies are bound to the calling agent ------------------------

bound_policies contains id if {
	some binding in object.get(data.bindings, input.agent.namespace, {})
	binding_selects(binding)
	some name in binding.policies
	id := sprintf("AgentPolicy/%s/%s", [input.agent.namespace, name])
	data.policies[id]
}

binding_selects(binding) if {
	name := input.agent.labels["agents.tfg.dev/agent"]
	name in binding.agents
}

binding_selects(binding) if {
	selector := binding.agentSelector
	selector_matches(selector, input.agent.labels)
}

# Rules of the bound policies about the connector of this call.
policy_rules(kind) := [rule |
	some id in bound_policies
	some rule in data.policies[id][kind]
	rule.connector in {"*", input.connector}
]

# A policy with a rule that could not be compiled closes every call.
broken_policies := sort([id | some id in bound_policies; data.policies[id].broken])

broken_policy := broken_policies[0] if count(broken_policies) > 0

# --- which rules match the call ------------------------------------------------

# Rules that name the tool, by "<grant>/<rule>".
named[id] := rule if {
	some grant in selecting
	some rule in data.grants[grant].rules
	covers(rule)
	id := sprintf("%s/%s", [grant, rule.name])
}

covers(rule) if input.tool in rule.tools

covers(rule) if "*" in rule.tools

# Rules by method and path of http connectors: a rule names the call if it
# lists its method, and matches it if one of its paths matches too.
http_named[id] := rule if {
	some grant in selecting
	some rule in data.grants[grant].httpRules
	input.http.method in rule.methods
	id := sprintf("%s/%s", [grant, rule.name])
}

named[id] := rule if some id, rule in http_named

matching[id] := rule if {
	some id, rule in http_named
	some pattern in rule.patterns
	regex.match(pattern, input.http.path)
}

# Rules whose conditions on the arguments all hold.
matching[id] := rule if {
	some id, rule in named
	not http_named[id]
	every condition in rule.when {
		holds(condition)
	}
}

# The value of an argument; undefined if it is absent. Only objects are
# traversed: a path never reaches into a list.
argument(path) := value if walk(input.arguments, [path, value])

is_present(path) if _ := argument(path)

# Strings compare as they are; numbers and booleans by their JSON text.
# Lists, objects and null have no text and never equal a value.
text(value) := value if is_string(value)

text(value) := json.marshal(value) if is_number(value)

text(value) := json.marshal(value) if is_boolean(value)

in_values(c) if text(argument(c.path)) in c.values

matches_any(c) if {
	value := text(argument(c.path))
	some pattern in c.patterns
	regex.match(pattern, value)
}

holds(c) if {
	c.operator == "In"
	in_values(c)
}

# NotIn and NotMatches hold for a missing argument, as the API documents.
holds(c) if {
	c.operator == "NotIn"
	not in_values(c)
}

holds(c) if {
	c.operator == "Matches"
	matches_any(c)
}

holds(c) if {
	c.operator == "NotMatches"
	not matches_any(c)
}

holds(c) if {
	c.operator == "HasPrefix"
	value := argument(c.path)
	is_string(value)
	some prefix in c.values
	startswith(value, prefix)
}

# Only real numbers compare: "30" (a string) is not a number.
holds(c) if {
	c.operator == "LessOrEqual"
	value := argument(c.path)
	is_number(value)
	value <= c.number
}

holds(c) if {
	c.operator == "GreaterOrEqual"
	value := argument(c.path)
	is_number(value)
	value >= c.number
}

holds(c) if {
	c.operator == "Exists"
	is_present(c.path)
}

holds(c) if {
	c.operator == "DoesNotExist"
	not is_present(c.path)
}

# Deny and approval rules (of grants and policies) that match the call.
call_matches(rule) if {
	rule.tools
	covers(rule)
	every condition in rule.when {
		holds(condition)
	}
}

call_matches(rule) if {
	rule.methods
	input.http.method in rule.methods
	some pattern in rule.patterns
	regex.match(pattern, input.http.path)
}

denials[id] := rule if {
	some grant in selecting
	some rule in object.get(data.grants[grant], "denyRules", [])
	call_matches(rule)
	id := sprintf("%s/%s", [rule.grant, rule.name])
}

denials[id] := rule if {
	some rule in policy_rules("deny")
	call_matches(rule)
	id := sprintf("%s/%s", [rule.grant, rule.name])
}

policy_held[id] := rule if {
	some rule in policy_rules("approval")
	call_matches(rule)
	id := sprintf("%s/%s", [rule.grant, rule.name])
}

# --- the decision --------------------------------------------------------------

# Matching rules that let the call through as it is, and those that hold it.
free := sort([id | some id, rule in matching; not rule.requireApproval])

held := sort([id | some id, rule in matching; rule.requireApproval])

denied := sort(object.keys(denials))

holds_for_policy := sort(object.keys(policy_held))

default allowed_somehow := false

allowed_somehow if count(matching) > 0

default decision := {"action": "deny", "reason": "no-grant"}

decision := {"action": "deny", "reason": "tool-not-allowed"} if {
	count(denied) == 0
	not broken_policy
	count(selecting) > 0
	count(named) == 0
}

decision := {"action": "deny", "reason": "arguments-not-allowed", "considered": sort(object.keys(named))} if {
	count(denied) == 0
	not broken_policy
	count(named) > 0
	count(matching) == 0
}

# A deny rule wins over everything.
decision := {"action": "deny", "reason": "denied-by-rule", "rule": denials[denied[0]]} if count(denied) > 0

decision := {"action": "deny", "reason": "policy-invalid", "rule": {"grant": broken_policy, "name": "invalid"}} if {
	count(denied) == 0
	broken_policy
}

decision := {"action": "allow", "reason": "allowed", "rule": matching[free[0]]} if {
	count(denied) == 0
	not broken_policy
	count(free) > 0
	count(held) == 0
	count(holds_for_policy) == 0
}

# Any rule that matches and asks for approval holds the call: a grant rule...
decision := {
	"action": "approve",
	"reason": "approval-required",
	"rule": rule,
	"timeoutSeconds": data.grants[rule.grant].approvalTimeoutSeconds,
} if {
	count(denied) == 0
	not broken_policy
	count(held) > 0
	rule := matching[held[0]]
}

# ...or a rule of a bound policy, once a grant allows the call.
decision := {
	"action": "approve",
	"reason": "approval-required",
	"rule": rule,
	"timeoutSeconds": rule.timeoutSeconds,
} if {
	count(denied) == 0
	not broken_policy
	count(held) == 0
	allowed_somehow
	count(holds_for_policy) > 0
	rule := policy_held[holds_for_policy[0]]
}

# --- what the agent is shown ------------------------------------------------------

# What the grants of the agent say about the connector, whatever the call:
# the tool names its rules cover ("*" included) and its rules by method and
# path. The decision service filters the connector's tool list with it.
visibility := {
	"tools": {tool |
		some grant in selecting
		some rule in data.grants[grant].rules
		some tool in rule.tools
	},
	# Tools a deny rule without conditions always refuses: not listed.
	"hidden": {tool |
		some rule in unconditional_denials
		some tool in rule.tools
	},
	"http": [{"methods": rule.methods, "paths": rule.paths} |
		some grant in selecting
		some rule in data.grants[grant].httpRules
	],
}

unconditional_denials contains rule if {
	some grant in selecting
	some rule in object.get(data.grants[grant], "denyRules", [])
	rule.tools
	count(rule.when) == 0
}

unconditional_denials contains rule if {
	some rule in policy_rules("deny")
	rule.tools
	count(rule.when) == 0
}
