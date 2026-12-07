package authz

// ActionRead is the canonical catalog action for read-only requests. Services
// must emit this value for reads so the degradation policy can classify the
// request without comparing scattered string literals.
const ActionRead = "read"

// IsReadAction reports whether action is a read action. Every other action
// (write, delete, ack, close, submit, cancel, change-lifecycle, ...) is treated
// as non-read by allow-read-when-invalid / deny-writes-when-stale.
//
// There is intentionally no IsWriteAction: deny-writes-when-stale denies every
// non-read action, so a newly introduced action fails closed by default instead
// of needing to be added to a write list.
func IsReadAction(action string) bool {
	return action == ActionRead
}
