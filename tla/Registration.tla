---- MODULE Registration ----

VARIABLES phase, storeReady, parserSupported, connected, hubWritable

vars == <<phase, storeReady, parserSupported, connected, hubWritable>>

Init ==
  /\ phase = "pending"
  /\ storeReady \in BOOLEAN
  /\ parserSupported \in BOOLEAN
  /\ connected = TRUE
  /\ hubWritable \in BOOLEAN

Register ==
  /\ connected
  /\ phase \in {"pending", "retry"}
  /\ phase' = IF ~hubWritable THEN "retry"
              ELSE IF ~parserSupported THEN "unsupported"
              ELSE IF ~storeReady THEN "retry"
              ELSE "acknowledged"
  /\ UNCHANGED <<storeReady, parserSupported, connected, hubWritable>>

RecoverStore ==
  /\ ~storeReady
  /\ storeReady' = TRUE
  /\ UNCHANGED <<phase, parserSupported, connected, hubWritable>>

UpgradeHub ==
  /\ ~parserSupported
  /\ parserSupported' = TRUE
  /\ connected' = FALSE
  /\ UNCHANGED <<phase, storeReady, hubWritable>>

Reconnect ==
  /\ ~connected
  /\ connected' = TRUE
  /\ phase' = "pending"
  /\ UNCHANGED <<storeReady, parserSupported, hubWritable>>

ReopenWrites ==
  /\ ~hubWritable
  /\ hubWritable' = TRUE
  /\ UNCHANGED <<phase, storeReady, parserSupported, connected>>

Probe ==
  /\ connected
  /\ phase = "acknowledged"
  /\ phase' = "ready"
  /\ UNCHANGED <<storeReady, parserSupported, connected, hubWritable>>

Next == Register \/ RecoverStore \/ UpgradeHub \/ Reconnect \/ ReopenWrites \/ Probe

ProbeRequiresRegistration ==
  phase = "ready" => connected /\ parserSupported /\ storeReady

ReadOnlyRefusesRegistration ==
  ~hubWritable => phase \in {"pending", "retry"}

Recovers == <> (phase = "ready")

ReadOnlyIsTemporary ==
  (~hubWritable /\ parserSupported /\ storeReady /\ connected) ~> (phase = "ready")

Spec ==
  /\ Init
  /\ [][Next]_vars
  /\ WF_vars(Register)
  /\ WF_vars(RecoverStore)
  /\ WF_vars(UpgradeHub)
  /\ WF_vars(Reconnect)
  /\ WF_vars(ReopenWrites)
  /\ WF_vars(Probe)

====
