---- MODULE ReplicaEnrollment ----
EXTENDS Naturals, FiniteSets

CONSTANT Tokens
VARIABLES disk, active, received, issued, used, synced
vars == <<disk, active, received, issued, used, synced>>

Init ==
    /\ disk \in {"empty", "foreign"}
    /\ active = {}
    /\ received = "none"
    /\ issued = {}
    /\ used = {}
    /\ synced = FALSE

Request ==
    /\ disk = "empty"
    /\ received = "none"
    /\ \E t \in Tokens \ issued :
        /\ issued' = issued \cup {t}
        /\ active' = active \cup {t}
        /\ received' \in {t, "none"}
    /\ UNCHANGED <<disk, used, synced>>

Save ==
    /\ received \in Tokens
    /\ disk = "empty"
    /\ disk' = received
    /\ received' = "none"
    /\ UNCHANGED <<active, issued, used, synced>>

Conflict ==
    /\ received \in Tokens
    /\ disk = "empty"
    /\ disk' = "foreign"
    /\ UNCHANGED <<active, received, issued, used, synced>>

Cancel ==
    /\ received \in Tokens
    /\ active' \in {active, active \ {received}}
    /\ received' = "none"
    /\ UNCHANGED <<disk, issued, used, synced>>

Sync ==
    /\ disk \in active
    /\ used' = used \cup {disk}
    /\ synced' \in {TRUE, synced}
    /\ UNCHANGED <<disk, active, issued, received>>

Next == Request \/ Save \/ Conflict \/ Cancel \/ Sync
Spec == Init /\ [][Next]_vars
LocalTokenIsActive == disk \in Tokens => disk \in active
OnlyLocalTokenUsed == used \subseteq ({disk} \cap Tokens)
NoReplacement == [][disk # "empty" => (disk' = disk /\ issued' = issued)]_vars
====
