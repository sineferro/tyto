// SPDX-License-Identifier: BSD-3-Clause

package profile

// Writes are how a controller answers the writes it judges: the answer to one it applied, and its refusals. An args
// tag names the arguments that a refusal comes with, in their order; one with no such tag comes with none.
type Writes struct {
	Done Value[Refusal] `yaml:"done,omitempty" sourced:"write applied"` // a write applied
	// any write while the controller is not ready
	NotReady Value[Refusal] `yaml:"notReady,omitempty" sourced:"write while not ready"`
	// a configuration or firmware write while the controller is in lockdown
	Lockdown Value[Refusal] `yaml:"lockdown,omitempty" sourced:"write in lockdown"`
	// a property outside the writable set, or an unbound one with a machine effect
	NotWritable Value[Refusal] `yaml:"notWritable,omitempty" sourced:"property not writable" args:"property"`
	// a value outside the property's allowable values
	NotInList Value[Refusal] `yaml:"notInList,omitempty" sourced:"value not in list" args:"value,property"`
	// a value of another JSON type than the property's
	TypeError Value[Refusal] `yaml:"typeError,omitempty" sourced:"value of another type" args:"value,property"`
	// a value longer than the controller holds
	Format Value[Refusal] `yaml:"format,omitempty" sourced:"value too long" args:"value,property"`
	// a body that is not one JSON object, or an action body naming no parameter of it
	Malformed Value[Refusal] `yaml:"malformed,omitempty" sourced:"malformed write"`
	// an action the controller does not carry out, every firmware upload among them
	Unsupported Value[Refusal] `yaml:"unsupported,omitempty" sourced:"action not supported" args:"action"`
	// a write the machine did not carry out
	Machine Value[Refusal] `yaml:"machine,omitempty" sourced:"write the machine refused"`
	// a create naming what the controller already holds
	Exists Value[Refusal] `yaml:"exists,omitempty" sourced:"create of what exists" args:"type,property,value"`
	// a create lacking a property it must set
	Missing Value[Refusal] `yaml:"missing,omitempty" sourced:"create missing a property" args:"property"`
	// a create past the most the controller holds
	Limit Value[Refusal] `yaml:"limit,omitempty" sourced:"create past the limit"`
	// Precondition is a PATCH whose If-Match names no tag of the resource as it stands; a family with none takes
	// If-Match as it comes.
	Precondition Value[Refusal] `yaml:"precondition,omitempty" sourced:"write under a stale tag,optional"`
	// Annotated has a property's refusal written as "<property>@Message.ExtendedInfo", with no error object.
	Annotated Value[bool] `yaml:"annotated,omitempty" sourced:"property refusal under the property"`
}
