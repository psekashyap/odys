package actuator

import (
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// ActuatorBadDeploy (F6) is good image -> bad image -> observe regression ->
// restore good image.
//
// The image identity is not a numeric parameter and never enters the handle.
// bad_variant selects a pre-registered bad image variant; the previous good
// image is captured target-side under the single-use idempotency key when the
// mutation is applied. Restore intent is the persisted CONTROLLER_RECOVER
// intent plus restore_on_recover=1, so a fresh controller restores the good
// image from the journal alone. Restoring is experiment cleanup, not
// autonomous rollback.
const ActuatorBadDeploy = "F-BAD-DEPLOY"

var defF6 = Definition{
	ID: ActuatorBadDeploy,
	Requirements: Requirements{
		Provider:  provider.KindKubernetes,
		Operation: "kubernetes.image_swap",
		Params: map[string]ParamBound{
			"bad_variant":        {Min: 1, Max: 16},
			"restore_on_recover": {Min: 1, Max: 1},
		},
	},
	RecoveryMode:      fault.ControllerReconcile,
	RecoveryRationale: "The bad image stays deployed until the previous good image is restored; restoring it is experiment cleanup driven by the controller, not autonomous rollback.",
	AffectedSignal:    "bad_image_ops",
}

func regF6() Registration {
	return Registration{Definition: defF6, New: func(env Env) fault.Actuator { return newImpl(defF6, env) }}
}
