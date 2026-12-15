package decider

// Hold/guard reason codes this package ever journals. Table-driven tests
// pin these exact strings.
const (
	ReasonNotArmed      = "not_armed"
	ReasonKilled        = "killed"
	ReasonHold          = "hold"
	ReasonLowConfidence = "low_confidence"
	ReasonLowSetupScore = "low_setup_score"
	ReasonHighRisk      = "high_risk"
	ReasonJevError      = "jev_error"
	ReasonBadResponse   = "bad_response"
	ReasonSizeInvalid   = "size_invalid"
	// ReasonFetchError is a symbol whose bars or quote could not be read.
	// The scan counts it as failed and evaluates nothing for it.
	ReasonFetchError = "fetch_error"
	// ReasonCursorError is an unreadable or unwritable scan cursor. The
	// tick holds rather than trading a batch it cannot record.
	ReasonCursorError = "cursor_error"
	// ReasonNoSymbols is a tick with an empty universe or a batch where
	// every symbol was skipped.
	ReasonNoSymbols = "no_symbols"
	// ReasonLLMBudget is a tick that may not call Jev because the UTC
	// day's call cap is spent, or because the journal that proves how
	// much is spent could not be read. No Jev call, no order.
	ReasonLLMBudget  = "llm_budget"
	ReasonNoExitPlan = "no_exit_plan"
	ReasonMonteCarlo = "montecarlo"

	ReasonMarketClosed = "market_closed"
	// Quote guards — skip the tick when the quote cannot be trusted.
	ReasonQuoteInvalid = "quote_invalid" // non-positive bid/ask or ask<=bid
	ReasonQuoteStale   = "quote_stale"   // timestamp missing, unparsable, or older than max age
	ReasonQuoteWide    = "quote_wide"    // spread exceeds the bps threshold
)
