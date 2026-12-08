---- MODULE Invitations ----
EXTENDS Naturals

CONSTANTS Devices, Requests

VARIABLES active, granted, issued, open, joined, expired, seen

Keys == Devices \X Requests
vars == <<active, granted, issued, open, joined, expired, seen>>

Init ==
  /\ active = Devices
  /\ granted = {}
  /\ issued = {}
  /\ open = {}
  /\ joined = {}
  /\ expired = {}
  /\ seen = {}

Grant(d) ==
  /\ d \in active \ granted
  /\ granted' = granted \cup {d}
  /\ UNCHANGED <<active, issued, open, joined, expired, seen>>

Withdraw(d) ==
  /\ d \in granted
  /\ granted' = granted \ {d}
  /\ UNCHANGED <<active, issued, open, joined, expired, seen>>

Revoke(d) ==
  /\ d \in active
  /\ active' = active \ {d}
  /\ granted' = granted \ {d}
  /\ UNCHANGED <<issued, open, joined, expired, seen>>

Issue(d, r) ==
  /\ d \in active \cap granted
  /\ LET key == <<d, r>> IN
       IF key \in issued THEN UNCHANGED <<issued, open>>
       ELSE /\ issued' = issued \cup {key}
            /\ open' = open \cup {key}
  /\ UNCHANGED <<active, granted, joined, expired, seen>>

Consume(key) ==
  /\ key \in open
  /\ open' = open \ {key}
  /\ joined' = joined \cup {key}
  /\ UNCHANGED <<active, granted, issued, expired, seen>>

Expire(key) ==
  /\ key \in open
  /\ open' = open \ {key}
  /\ expired' = expired \cup {key}
  /\ UNCHANGED <<active, granted, issued, joined, seen>>

ReadJoined(d, key) ==
  /\ d \in active \cap granted
  /\ key[1] = d
  /\ key \in joined
  /\ seen' = seen \cup {<<d, key>>}
  /\ UNCHANGED <<active, granted, issued, open, joined, expired>>

Next ==
  \/ \E d \in Devices : Grant(d) \/ Withdraw(d) \/ Revoke(d)
  \/ \E d \in Devices, r \in Requests : Issue(d, r)
  \/ \E key \in Keys : Consume(key) \/ Expire(key)
  \/ \E d \in Devices, key \in Keys : ReadJoined(d, key)

GrantedDevicesAreActive == granted \subseteq active
InvitationLifecycle ==
  /\ issued = open \cup joined \cup expired
  /\ open \cap joined = {}
  /\ open \cap expired = {}
  /\ joined \cap expired = {}
StatusIsOwned == \A report \in seen : report[1] = report[2][1] /\ report[2] \in joined
OnlyAuthorizedOperations ==
  [][ /\ \A key \in issued' \ issued : key[1] \in active \cap granted
      /\ \A report \in seen' \ seen : report[1] \in active \cap granted ]_vars

Spec == Init /\ [][Next]_vars

====
