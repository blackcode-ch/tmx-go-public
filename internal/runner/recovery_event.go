package runner

// RecoverySignal is the runner's turn evidence. Fleet binds it to the source
// process and assigns identities, timestamps and ordering.
type RecoverySignal struct {
	TurnID     string
	DeliveryID string
	Detail     RecoveryDetail
}

type RecoveryDetail struct {
	Evidence  string        `json:"evidence,omitempty"`
	ReceiptID string        `json:"receipt_id,omitempty"`
	Reason    WaitingReason `json:"reason,omitempty"`
	Status    TurnOutcome   `json:"status,omitempty"`
}

type WaitingReason string

const (
	WaitRoutineInput          WaitingReason = "routine_input"
	WaitOwnerOrReservedAction WaitingReason = "owner_or_reserved_action"
	WaitPermission            WaitingReason = "permission"
	WaitAmbiguous             WaitingReason = "ambiguous"
	WaitUnavailable           WaitingReason = "unavailable"
)

type TurnOutcome string

const (
	TurnCompleted  TurnOutcome = "completed"
	TurnFailed     TurnOutcome = "failed"
	TurnCancelled  TurnOutcome = "cancelled"
	TurnUnresolved TurnOutcome = "unresolved"
)
