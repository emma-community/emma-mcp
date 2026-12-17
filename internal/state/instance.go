package state

// Copied from emma-cli-v3 internal/cli/instance.go (origin/main ec5c3bd):
// attribute, instanceName, machineState, stateOf (InstanceState) and the
// eligible operations of operationsView. Adapted: exported; an instance
// without a name is "" rather than the table's "-". The commands, the
// day-2 actions and their state check (act, checkState, settle,
// targetStates) are left out.

import (
	emma "github.com/emma-community/emma-go-sdk-v3"
)

// Attribute returns the value of the instance's attribute key.
func Attribute(in *emma.Instance, key string) (any, bool) {
	for _, a := range deref(in.Attributes) {
		if a.AttributeKey == key {
			return a.Value, true
		}
	}
	return nil, false
}

// Name is the instance's name attribute, or "".
func Name(in *emma.Instance) string {
	if v, ok := Attribute(in, "name"); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// MachineState is a machine's operational state: its "status" attribute
// (POWERED_ON, POWERED_OFF, …), which State Sync writes as the provider is
// observed. Products other than machines have none.
func MachineState(in *emma.Instance) (string, bool) {
	v, ok := Attribute(in, "status")
	s, isString := v.(string)
	return s, ok && isString && s != ""
}

// InstanceState (the CLI's stateOf) is the state a day-2 operation is
// judged by: the machine state when the instance has one, else its record
// status.
func InstanceState(in *emma.Instance) string {
	if s, ok := MachineState(in); ok {
		return s
	}
	return string(in.Status)
}

// Eligible names the operations an instance can do now, and the others
// with why not: "PAUSE", "RESUME (WRONG_PRODUCT_STATE, needs POWERED_OFF)".
func Eligible(ops *emma.InstanceOperations) (now, not []string) {
	for _, o := range ops.Operations {
		if o.IsEligible {
			now = append(now, string(o.OperationType))
			continue
		}
		reason := "not eligible"
		if o.IneligibilityReason != nil {
			reason = string(*o.IneligibilityReason)
			if o.RequiredProductState != nil {
				reason += ", needs " + *o.RequiredProductState
			}
		}
		not = append(not, string(o.OperationType)+" ("+reason+")")
	}
	return now, not
}
