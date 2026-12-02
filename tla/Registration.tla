---- MODULE Registration ----

VARIABLES phase, storeReady, parserSupported, connected

vars == <<phase, storeReady, parserSupported, connected>>

Init ==
  /\ phase = "pending"
  /\ storeReady \in BOOLEAN
  /\ parserSupported \in BOOLEAN
  /\ connected = TRUE

Register ==
  /\ connected
  /\ phase \in {"pending", "retry"}
  /\ phase' = IF ~parserSupported THEN "unsupported"
              ELSE IF ~storeReady THEN "retry"
              ELSE "acknowledged"
  /\ UNCHANGED <<storeReady, parserSupported, connected>>

RecoverStore ==
  /\ ~storeReady
  /\ storeReady' = TRUE
  /\ UNCHANGED <<phase, parserSupported, connected>>

UpgradeHub ==
  /\ ~parserSupported
  /\ parserSupported' = TRUE
  /\ connected' = FALSE
  /\ UNCHANGED <<phase, storeReady>>

Reconnect ==
  /\ ~connected
  /\ connected' = TRUE
  /\ phase' = "pending"
  /\ UNCHANGED <<storeReady, parserSupported>>

Probe ==
  /\ connected
  /\ phase = "acknowledged"
  /\ phase' = "ready"
  /\ UNCHANGED <<storeReady, parserSupported, connected>>

Next == Register \/ RecoverStore \/ UpgradeHub \/ Reconnect \/ Probe

ProbeRequiresRegistration ==
  phase = "ready" => connected /\ parserSupported /\ storeReady

Recovers == <> (phase = "ready")

Spec ==
  /\ Init
  /\ [][Next]_vars
  /\ WF_vars(Register)
  /\ WF_vars(RecoverStore)
  /\ WF_vars(UpgradeHub)
  /\ WF_vars(Reconnect)
  /\ WF_vars(Probe)

====
