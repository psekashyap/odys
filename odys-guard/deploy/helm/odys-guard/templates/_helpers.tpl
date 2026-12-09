{{/* Names */}}
{{- define "odys-guard.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "odys-guard.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "odys-guard.labels" -}}
app.kubernetes.io/name: {{ include "odys-guard.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "odys-guard.selectorLabels" -}}
app.kubernetes.io/name: {{ include "odys-guard.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/* Guard's ServiceAccount and the username the API server gives it. */}}
{{- define "odys-guard.serviceAccountName" -}}
{{- include "odys-guard.fullname" . -}}
{{- end -}}

{{- define "odys-guard.serviceAccountUser" -}}
{{- printf "system:serviceaccount:%s:%s" .Release.Namespace (include "odys-guard.serviceAccountName" .) -}}
{{- end -}}

{{/* Cluster-scoped objects carry the namespace so that two releases never collide. */}}
{{- define "odys-guard.clusterName" -}}
{{- printf "%s-%s" .Release.Namespace (include "odys-guard.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "odys-guard.image" -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) -}}
{{- end -}}
{{- end -}}

{{/*
The allowed namespaces, validated. Guard's own namespace and the system namespaces are never allowed
(POLICY.md section 5); the chart refuses to bind Guard there rather than render a RoleBinding Guard's own
policy would reject.
*/}}
{{- define "odys-guard.allowedNamespaces" -}}
{{- $allow := dig "namespaces" "allow" (list) .Values.policy -}}
{{- $forbidden := list "kube-system" "kube-public" "kube-node-lease" .Release.Namespace -}}
{{- range $ns := $allow -}}
{{- if not (kindIs "string" $ns) -}}
{{- fail (printf "policy.namespaces.allow: %v is not a namespace name" $ns) -}}
{{- end -}}
{{- if has $ns $forbidden -}}
{{- fail (printf "policy.namespaces.allow: %q is Guard's own or a system namespace and is never allowed" $ns) -}}
{{- end -}}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $ns) -}}
{{- fail (printf "policy.namespaces.allow: %q is not a valid namespace name (exact names only)" $ns) -}}
{{- end -}}
{{- end -}}
{{- if ne (len $allow) (len (uniq $allow)) -}}
{{- fail "policy.namespaces.allow: duplicate namespace" -}}
{{- end -}}
{{- toJson $allow -}}
{{- end -}}

{{/* actions.delete_pod.evict, default true (POLICY.md section 17). */}}
{{- define "odys-guard.evict" -}}
{{- $v := dig "actions" "delete_pod" "evict" true .Values.policy -}}
{{- if not (kindIs "bool" $v) -}}
{{- fail "policy.actions.delete_pod.evict must be true or false" -}}
{{- end -}}
{{- ternary "true" "false" $v -}}
{{- end -}}

{{/*
Node patch is needed only when cordon or uncordon can run: `experimental.cordon` is on (POLICY.md section
21; off by default) and either tier is not `deny`. The policy defaults are approval (cordon) and auto
(uncordon), so an absent tier counts as enabled. Kept in step with `expected_rbac` in guard-server.
*/}}
{{- define "odys-guard.cordonEnabled" -}}
{{- $on := dig "experimental" "cordon" false .Values.policy -}}
{{- if not (kindIs "bool" $on) -}}
{{- fail "policy.experimental.cordon must be true or false" -}}
{{- end -}}
{{- $c := dig "actions" "cordon" "tier" "approval" .Values.policy -}}
{{- $u := dig "actions" "uncordon" "tier" "approval" .Values.policy -}}
{{- ternary "true" "false" (and $on (or (ne $c "deny") (ne $u "deny"))) -}}
{{- end -}}

{{/* admission.validationActions, validated: Deny and Warn never together (API server rule). */}}
{{- define "odys-guard.validationActions" -}}
{{- $va := .Values.admission.validationActions -}}
{{- if eq (len $va) 0 -}}
{{- fail "admission.validationActions must not be empty" -}}
{{- end -}}
{{- range $a := $va -}}
{{- if not (has $a (list "Deny" "Warn" "Audit")) -}}
{{- fail (printf "admission.validationActions: unknown action %q (Deny, Warn, Audit)" $a) -}}
{{- end -}}
{{- end -}}
{{- if and (has "Deny" $va) (has "Warn" $va) -}}
{{- fail "admission.validationActions: Deny and Warn cannot be combined; use [Deny] or [Deny, Audit]" -}}
{{- end -}}
{{- if ne (len $va) (len (uniq $va)) -}}
{{- fail "admission.validationActions: duplicate action" -}}
{{- end -}}
{{- toJson $va -}}
{{- end -}}

{{/* The audit volume size by the rule of DESIGN.md section 7, in GiB, rounded up. */}}
{{- define "odys-guard.pvcSize" -}}
{{- if .Values.persistence.size -}}
{{- .Values.persistence.size -}}
{{- else -}}
{{- $agents := int64 .Values.persistence.sizing.agents -}}
{{- $days := int64 .Values.persistence.sizing.days -}}
{{- if or (lt $agents 1) (lt $days 1) -}}
{{- fail "persistence.sizing.agents and persistence.sizing.days must be at least 1" -}}
{{- end -}}
{{- /* 60 requests per minute, 1440 minutes per day, 64 KiB per request */ -}}
{{- $bytes := mul 60 1440 65536 $agents $days -}}
{{- $gib := int64 1073741824 -}}
{{- $size := div $bytes $gib -}}
{{- if gt (mod $bytes $gib) 0 -}}{{- $size = add1 $size -}}{{- end -}}
{{- printf "%dGi" $size -}}
{{- end -}}
{{- end -}}

{{/*
Admission policies (DESIGN.md section 12.5, SECURITY.md section 6.2).

odys-guard.breakGlassGroup: the one group that guard-workloads, guard-namespaces and guard-nodes always
exempt, so that they can never lock administrators out (SECURITY.md section 6.2). It can be renamed and
never removed: an empty name, or a group every caller or every kubelet is in, is refused.
*/}}
{{- define "odys-guard.breakGlassGroup" -}}
{{- $g := dig "breakGlass" "group" "" .Values.admission | toString | trim -}}
{{- if not $g -}}
{{- fail "admission.breakGlass.group must not be empty: the break-glass group is what keeps the admission policies from locking administrators out" -}}
{{- end -}}
{{- if has $g (list "system:authenticated" "system:unauthenticated" "system:serviceaccounts" "system:nodes") -}}
{{- fail (printf "admission.breakGlass.group: %q holds far more than administrators; name a group of its own" $g) -}}
{{- end -}}
{{- $g -}}
{{- end -}}

{{/*
odys-guard.admissionGroups: the exempt groups of every policy that constrains other identities, as a JSON
list: the break-glass group first, always, then the operator's own, validated. A group that holds far
more than one identity is refused for every policy.
*/}}
{{- define "odys-guard.admissionGroups" -}}
{{- $groups := .Values.admission.exempt.groups | uniq -}}
{{- range $g := $groups -}}
{{- if has $g (list "system:authenticated" "system:unauthenticated" "system:serviceaccounts") -}}
{{- fail (printf "admission.exempt.groups: %q would exempt far more than one identity; name the identities instead" $g) -}}
{{- end -}}
{{- end -}}
{{- toJson (concat (list (include "odys-guard.breakGlassGroup" .)) $groups | uniq) -}}
{{- end -}}

{{/*
odys-guard.callerNotExempt: the CEL match condition that skips a policy for its exempt callers. Takes a
dict with `users` and `groups` (lists; usernames and groups are compared exactly). An empty group list
leaves the group clause out.
*/}}
{{- define "odys-guard.callerNotExempt" -}}
{{- $users := .users -}}
{{- $groups := .groups -}}
!(request.userInfo.username in [
{{- range $i, $u := $users }}
  {{ toJson $u }}{{ if lt (add1 $i) (len $users) }},{{ end }}
{{- end }}
])
{{- if $groups }} &&
!(has(request.userInfo.groups) && request.userInfo.groups.exists(g, g in [
{{- range $i, $g := $groups }}
  {{ toJson $g }}{{ if lt (add1 $i) (len $groups) }},{{ end }}
{{- end }}
]))
{{- end -}}
{{- end -}}

{{/*
odys-guard.workloadRules: the resource rules of guard-workloads, which guard-stop shares. Takes a dict
with `root` (the chart context), `evictions` (match CREATE on pods/eviction) and `extra` (append
admission.extraResources). guard-stop passes extra false: it has no namespace selector, and an extra
resource such as ConfigMaps or Events would stop Guard's anchor writes and Events during STOP.
Subresources are listed by name: "*" does not match them. The status subresources are listed because a
write through them carries metadata (ownerReferences, finalizers, annotations) through: a dangling
owner written there makes the garbage collector delete the workload. Their regular writers are the four
workload controllers, which are exempt.
*/}}
{{- define "odys-guard.workloadRules" -}}
{{- $v := .root.Values.admission -}}
- apiGroups: ["apps"]
  apiVersions: ["*"]
  operations: ["CREATE", "UPDATE", "DELETE"]
  resources:
    - deployments
    - statefulsets
    - daemonsets
    - replicasets
    - deployments/scale
    - statefulsets/scale
    - replicasets/scale
    - deployments/status
    - statefulsets/status
    - daemonsets/status
    - replicasets/status
  scope: Namespaced
- apiGroups: [""]
  apiVersions: ["*"]
  operations: ["DELETE"]
  resources: ["pods"]
  scope: Namespaced
{{- if $v.matchExec }}
- apiGroups: [""]
  apiVersions: ["*"]
  operations: ["CONNECT"]
  resources: ["pods/exec", "pods/attach", "pods/portforward"]
  scope: Namespaced
- apiGroups: [""]
  apiVersions: ["*"]
  operations: ["UPDATE"]
  resources: ["pods/ephemeralcontainers"]
  scope: Namespaced
{{- end }}
{{- if .evictions }}
- apiGroups: [""]
  apiVersions: ["*"]
  operations: ["CREATE"]
  resources: ["pods/eviction"]
  scope: Namespaced
{{- end }}
{{- if .extra }}
{{- range $v.extraResources }}
- {{- toYaml (set (deepCopy .) "scope" "Namespaced") | nindent 2 }}
{{- end }}
{{- end }}
{{- end -}}
