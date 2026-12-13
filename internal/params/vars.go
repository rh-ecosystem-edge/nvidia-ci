package params

const privilegedLevel = "privileged"

// PrivilegedNSLabels represents privileged labels.
var PrivilegedNSLabels = map[string]string{
	"pod-security.kubernetes.io/audit":               privilegedLevel,
	"pod-security.kubernetes.io/enforce":             privilegedLevel,
	"pod-security.kubernetes.io/warn":                privilegedLevel,
	"security.openshift.io/scc.podSecurityLabelSync": "false",
}
