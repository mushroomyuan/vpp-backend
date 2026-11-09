package policy

// Spec is the typed body of a policy. Each Kind has exactly one Spec
// implementation, and the spec stored on a policy always matches its kind.
// New kinds add their own spec type; the envelope in Policy does not change.
type Spec interface {
	// Kind returns the policy kind this spec belongs to.
	Kind() Kind
	// Validate checks the spec fields.
	Validate() error
	// Clone returns a deep copy. Repositories return clones so callers
	// cannot mutate the stored spec.
	Clone() Spec
}
