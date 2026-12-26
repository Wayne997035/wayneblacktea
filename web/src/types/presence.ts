// Control-channel message shapes for asking the stronger model again
// (GTD:9b43a8fd). The server side of the same contract is
// internal/presence/protocol.go.

/** A turn keeps at most two answers: the first one and one re-answer. */
export type AnswerVersion = 1 | 2

export type ClientFrame =
  | { type: 'user.new_conversation' }
  // [F1224-504] no payload: it always means the run of the last accepted message
  | { type: 'user.interrupt' }
  // [F1224-544] no `image_id` key without an image
  | { type: 'user.text'; payload: { text: string; image_id?: string } }
  | { type: 'answer.retry'; payload: { turn_id: string } }
  | { type: 'answer.select'; payload: { turn_id: string; version: AnswerVersion } }

/** [F1224-509] Payload of `runtime.interrupted`; the server sends one per `user.interrupt`, in order. */
export interface InterruptedPayload {
  /** cancelled: a run was stopped. retracted: a sent result was taken out of history. none: neither. */
  outcome: 'cancelled' | 'retracted' | 'none'
  /** An approval card had been made, and it stays. */
  proposal: boolean
}

export interface RuntimeResultPayload {
  status: string
  text?: string
  error_code?: string
  finish_reason?: string
  run_id?: string
  /** "" when an ordinary message failed or was rejected; a re-answer always echoes it. */
  turn_id: string
  /** 1 or 2 on success, otherwise 0. */
  version: number
  /** "" when the run failed. */
  model: string
  can_reanswer: boolean
  /** This result answers an `answer.retry`. */
  retry: boolean
  /** [F1224-587] Only on a completed answer about an image; read it with `readPerception`. */
  perception?: unknown
}

/** [F1224-587] How a named thing was recognised. */
export type EntityBasis = 'code' | 'label' | 'appearance'

/** [F1224-587] What was seen in an attached image. */
export interface Perception {
  /** Read by software. `format` may be one this page does not know. */
  codes: { format: string; value: string }[]
  /** Text the model copied from the image. */
  text: string[]
  /** What the model took things to be. */
  entities: { name: string; basis: EntityBasis }[]
  /** What could not be made out. */
  uncertainty: string[]
}

// Reconnect and resume (GTD:357b8a7d). The server side is internal/presence.

/** Body of `POST /api/presence/sessions`. No `resume_id` asks for a new conversation. */
export interface SessionRequest {
  client_id: string
  resume_id?: string
  last_seq?: number
}

export interface SessionResponse {
  id: string
  /** Absent on a server without resume support, which means false. */
  resumed?: boolean
}
