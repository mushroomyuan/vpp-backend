package evaluation

import "fmt"

// Direction is one side of a power threshold: charge or discharge.
// It is vocabulary of the SOC evaluator (and future power-domain kinds):
// cooldown triggers are keyed by direction so a charge does not suppress a
// later discharge. The framework stores the trigger string without
// interpreting it.
type Direction string

const (
	DirectionCharge    Direction = "charge"
	DirectionDischarge Direction = "discharge"
)

// Validate accepts charge and discharge only.
func (d Direction) Validate() error {
	switch d {
	case DirectionCharge, DirectionDischarge:
		return nil
	default:
		return fmt.Errorf("evaluation: unknown direction %q", d)
	}
}
