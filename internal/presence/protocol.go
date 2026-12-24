package presence

// The contract of re-answering a turn with the stronger model. The web client
// mirrors it in web/src/types/presence.ts.

// Client -> server frame types.
const (
	frameUserText = "user.text"
	// frameAnswerRetry re-answers a turn: {turn_id}. [F1224-351]
	frameAnswerRetry = "answer.retry"
	// frameAnswerSelect picks the version of a turn on screen: {turn_id,
	// version}. It has no response frame. [F1224-350]
	frameAnswerSelect = "answer.select"
	// frameNewConversation discards the conversation and its stored summary; no
	// payload, no response frame. [F1224-426]
	frameNewConversation = "user.new_conversation"
)

// Fields runtime.result carries for re-answering.
const (
	// fieldTurnID is the completed turn; "" for a message that failed or was
	// refused; the requested id for every outcome of answer.retry.
	fieldTurnID = "turn_id"
	// fieldVersion is 1 or 2 on success, else 0.
	fieldVersion = "version"
	// fieldModel is the model of the last turn; "" on failure.
	fieldModel = "model"
	// fieldCanReanswer can only be true for version 1.
	fieldCanReanswer = "can_reanswer"
	// fieldRetry says this result answers an answer.retry.
	fieldRetry = "retry"
)

// errCodeReanswerUnavailable refuses an answer.retry: no stronger model, an
// unknown or too old turn, two versions already, or a proposal at or after the
// turn. [F1224-352]
const errCodeReanswerUnavailable = "reanswer_unavailable"

const (
	// MaxReanswerTurns is how many of the newest turns can be re-answered.
	// [F1224-352]
	MaxReanswerTurns = 20
	// MaxHistoryTurns is how many turns a session keeps, with the notes
	// between them. [F1224-350]
	MaxHistoryTurns = 25
)

type answerRetryPayload struct {
	TurnID string `json:"turn_id"`
}

type answerSelectPayload struct {
	TurnID  string `json:"turn_id"`
	Version int    `json:"version"`
}
