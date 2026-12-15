package launcher

// RecoveryEnv carries "<session>:<token>" into the reopened harness. Its hook or extension shows
// it back to walkie, which only trusts it when the claim saved on the session says the same.
const RecoveryEnv = "WALKIE_RECOVER"
