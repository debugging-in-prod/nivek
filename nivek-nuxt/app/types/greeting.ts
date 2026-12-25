// GET /greeting (internal/libraries/greeting Result). Both fields are omitted
// when there is nothing to show.
export type GreetingResponse = {
  greeting?: string
  // Nothing cached yet, but a line is being written: ask again shortly.
  pending?: boolean
}
