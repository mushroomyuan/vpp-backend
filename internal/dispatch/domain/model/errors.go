package model

import "errors"

// ErrInvalidTransition reports a state-machine transition the model rejects.
// It is permanent: retrying the same input cannot make the transition legal.
var ErrInvalidTransition = errors.New("dispatch: invalid state transition")
