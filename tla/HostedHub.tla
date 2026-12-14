---- MODULE HostedHub ----

EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Hubs,
  Hosts,
  Devices,
  MaxGen,
  MaxLen

VARIABLES
  generation,
  assignedHost,
  hostState,
  writerRunning,
  writerGen,
  durableCursor,
  durableGen,
  ackCursor,
  ownerHub,
  revoked,
  purged,
  backupCursor,
  backupRevoked,
  backupPurged,
  decisionRevoked,
  decisionPurged,
  serving,
  committedBy,
  restoredFromLag

vars == <<generation, assignedHost, hostState, writerRunning, writerGen,
          durableCursor, durableGen, ackCursor, ownerHub, revoked, purged,
          backupCursor, backupRevoked, backupPurged, decisionRevoked,
          decisionPurged, serving, committedBy, restoredFromLag>>

None == "none"

HostStates == {"alive", "partitioned", "fenced", "lost"}
ServingStates == {"alive", "partitioned"}

TypeOK ==
  /\ generation \in [Hubs -> 0..MaxGen]
  /\ assignedHost \in [Hubs -> Hosts \cup {None}]
  /\ hostState \in [Hosts -> HostStates]
  /\ writerRunning \in [Hubs -> [Hosts -> BOOLEAN]]
  /\ writerGen \in [Hubs -> [Hosts -> 0..MaxGen]]
  /\ durableCursor \in [Hubs -> 0..MaxLen]
  /\ durableGen \in [Hubs -> 0..MaxGen]
  /\ ackCursor \in [Hubs -> 0..MaxLen]
  /\ ownerHub \in [Devices -> Hubs \cup {None}]
  /\ revoked \in [Hubs -> SUBSET Devices]
  /\ purged \in [Hubs -> BOOLEAN]
  /\ backupCursor \in [Hubs -> 0..MaxLen]
  /\ backupRevoked \in [Hubs -> SUBSET Devices]
  /\ backupPurged \in [Hubs -> BOOLEAN]
  /\ decisionRevoked \in [Hubs -> SUBSET Devices]
  /\ decisionPurged \in [Hubs -> BOOLEAN]
  /\ serving \in [Hubs -> BOOLEAN]
  /\ committedBy \in [Hubs -> SUBSET Devices]
  /\ restoredFromLag \in [Hubs -> BOOLEAN]

Init ==
  /\ generation = [h \in Hubs |-> 0]
  /\ assignedHost = [h \in Hubs |-> None]
  /\ hostState = [n \in Hosts |-> "alive"]
  /\ writerRunning = [h \in Hubs |-> [n \in Hosts |-> FALSE]]
  /\ writerGen = [h \in Hubs |-> [n \in Hosts |-> 0]]
  /\ durableCursor = [h \in Hubs |-> 0]
  /\ durableGen = [h \in Hubs |-> 0]
  /\ ackCursor = [h \in Hubs |-> 0]
  /\ ownerHub = [d \in Devices |-> None]
  /\ revoked = [h \in Hubs |-> {}]
  /\ purged = [h \in Hubs |-> FALSE]
  /\ backupCursor = [h \in Hubs |-> 0]
  /\ backupRevoked = [h \in Hubs |-> {}]
  /\ backupPurged = [h \in Hubs |-> FALSE]
  /\ decisionRevoked = [h \in Hubs |-> {}]
  /\ decisionPurged = [h \in Hubs |-> FALSE]
  /\ serving = [h \in Hubs |-> FALSE]
  /\ committedBy = [h \in Hubs |-> {}]
  /\ restoredFromLag = [h \in Hubs |-> FALSE]

ProvisionHub(h, n) ==
  /\ generation[h] = 0
  /\ assignedHost[h] = None
  /\ hostState[n] = "alive"
  /\ generation' = [generation EXCEPT ![h] = 1]
  /\ assignedHost' = [assignedHost EXCEPT ![h] = n]
  /\ writerRunning' = [writerRunning EXCEPT ![h][n] = TRUE]
  /\ writerGen' = [writerGen EXCEPT ![h][n] = 1]
  /\ serving' = [serving EXCEPT ![h] = TRUE]
  /\ UNCHANGED <<hostState, durableCursor, durableGen, ackCursor, ownerHub,
                 revoked, purged, backupCursor, backupRevoked, backupPurged,
                 decisionRevoked, decisionPurged, committedBy, restoredFromLag>>

PairDevice(d, h) ==
  /\ generation[h] > 0
  /\ ownerHub[d] = None
  /\ ownerHub' = [ownerHub EXCEPT ![d] = h]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerRunning, writerGen,
                 durableCursor, durableGen, ackCursor, revoked, purged,
                 backupCursor, backupRevoked, backupPurged, decisionRevoked,
                 decisionPurged, serving, committedBy, restoredFromLag>>

WriteCommit(h, n, d) ==
  /\ serving[h]
  /\ assignedHost[h] = n
  /\ hostState[n] \in ServingStates
  /\ writerRunning[h][n]
  /\ writerGen[h][n] = generation[h]
  /\ ownerHub[d] = h
  /\ ~(d \in revoked[h])
  /\ ~purged[h]
  /\ ~restoredFromLag[h]
  /\ durableCursor[h] < MaxLen
  /\ durableCursor' = [durableCursor EXCEPT ![h] = durableCursor[h] + 1]
  /\ durableGen' = [durableGen EXCEPT ![h] = generation[h]]
  /\ committedBy' = [committedBy EXCEPT ![h] = committedBy[h] \cup {d}]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerRunning, writerGen,
                 ackCursor, ownerHub, revoked, purged, backupCursor,
                 backupRevoked, backupPurged, decisionRevoked, decisionPurged,
                 serving, restoredFromLag>>

DeliverAck(h) ==
  /\ serving[h]
  /\ assignedHost[h] # None
  /\ hostState[assignedHost[h]] \in ServingStates
  /\ writerRunning[h][assignedHost[h]]
  /\ writerGen[h][assignedHost[h]] = generation[h]
  /\ durableGen[h] = generation[h]
  /\ ackCursor[h] < durableCursor[h]
  /\ ackCursor' = [ackCursor EXCEPT ![h] = durableCursor[h]]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerRunning, writerGen,
                 durableCursor, durableGen, ownerHub, revoked, purged,
                 backupCursor, backupRevoked, backupPurged, decisionRevoked,
                 decisionPurged, serving, committedBy, restoredFromLag>>

ReplayLostRange(h) ==
  /\ restoredFromLag[h]
  /\ serving[h]
  /\ assignedHost[h] # None
  /\ hostState[assignedHost[h]] \in ServingStates
  /\ writerRunning[h][assignedHost[h]]
  /\ writerGen[h][assignedHost[h]] = generation[h]
  /\ ~purged[h]
  /\ durableCursor[h] < ackCursor[h]
  /\ durableCursor' = [durableCursor EXCEPT ![h] = durableCursor[h] + 1]
  /\ durableGen' = [durableGen EXCEPT ![h] = generation[h]]
  /\ restoredFromLag' = [restoredFromLag EXCEPT ![h] =
       durableCursor[h] + 1 < ackCursor[h]]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerRunning, writerGen,
                 ackCursor, ownerHub, revoked, purged, backupCursor,
                 backupRevoked, backupPurged, decisionRevoked,
                 decisionPurged, serving, committedBy>>

CrashWriter(h, n) ==
  /\ writerRunning[h][n]
  /\ writerRunning' = [writerRunning EXCEPT ![h][n] = FALSE]
  /\ serving' = [serving EXCEPT ![h] = IF assignedHost[h] = n THEN FALSE ELSE serving[h]]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerGen, durableCursor,
                 durableGen, ackCursor, ownerHub, revoked, purged, backupCursor,
                 backupRevoked, backupPurged, decisionRevoked, decisionPurged,
                 committedBy, restoredFromLag>>

RestartWriterSameHost(h, n) ==
  /\ ~serving[h]
  /\ assignedHost[h] = n
  /\ hostState[n] \in ServingStates
  /\ ~writerRunning[h][n]
  /\ generation[h] > 0
  /\ writerRunning' = [writerRunning EXCEPT ![h][n] = TRUE]
  /\ writerGen' = [writerGen EXCEPT ![h][n] = generation[h]]
  /\ serving' = [serving EXCEPT ![h] = TRUE]
  /\ UNCHANGED <<generation, assignedHost, hostState, durableCursor, durableGen,
                 ackCursor, ownerHub, revoked, purged, backupCursor,
                 backupRevoked, backupPurged, decisionRevoked, decisionPurged,
                 committedBy, restoredFromLag>>

NetworkPartition(n) ==
  /\ hostState[n] = "alive"
  /\ \E h \in Hubs : assignedHost[h] = n
  /\ hostState' = [hostState EXCEPT ![n] = "partitioned"]
  /\ UNCHANGED <<generation, assignedHost, writerRunning, writerGen, serving,
                 durableCursor, durableGen, ackCursor, ownerHub, revoked,
                 purged, backupCursor, backupRevoked, backupPurged,
                 decisionRevoked, decisionPurged, committedBy, restoredFromLag>>

LoseHost(n) ==
  /\ hostState[n] \in {"alive", "partitioned"}
  /\ \E h \in Hubs : assignedHost[h] = n
  /\ hostState' = [hostState EXCEPT ![n] = "lost"]
  /\ writerRunning' = [h \in Hubs |-> [writerRunning[h] EXCEPT ![n] = FALSE]]
  /\ serving' = [h \in Hubs |-> IF assignedHost[h] = n THEN FALSE ELSE serving[h]]
  /\ UNCHANGED <<generation, assignedHost, writerGen, durableCursor, durableGen,
                 ackCursor, ownerHub, revoked, purged, backupCursor,
                 backupRevoked, backupPurged, decisionRevoked, decisionPurged,
                 committedBy, restoredFromLag>>

FenceHost(n) ==
  /\ hostState[n] \in {"alive", "partitioned", "lost"}
  /\ \E h \in Hubs : assignedHost[h] = n
  /\ hostState' = [hostState EXCEPT ![n] = "fenced"]
  /\ serving' = [h \in Hubs |-> IF assignedHost[h] = n THEN FALSE ELSE serving[h]]
  /\ UNCHANGED <<generation, assignedHost, writerRunning, writerGen,
                 durableCursor, durableGen, ackCursor, ownerHub, revoked,
                 purged, backupCursor, backupRevoked, backupPurged,
                 decisionRevoked, decisionPurged, committedBy, restoredFromLag>>

FenceAndHandoff(h, newHost) ==
  /\ assignedHost[h] # None
  /\ LET oldHost == assignedHost[h]
     IN /\ oldHost # newHost
        /\ hostState[oldHost] = "fenced"
        /\ hostState[newHost] = "alive"
        /\ ~serving[h]
        /\ generation[h] < MaxGen
        /\ generation' = [generation EXCEPT ![h] = generation[h] + 1]
        /\ assignedHost' = [assignedHost EXCEPT ![h] = newHost]
        /\ writerRunning' = [writerRunning EXCEPT ![h][newHost] = TRUE]
        /\ writerGen' = [writerGen EXCEPT ![h][newHost] = generation[h] + 1]
        /\ serving' = [serving EXCEPT ![h] = TRUE]
        /\ UNCHANGED <<hostState, durableCursor, durableGen, ackCursor, ownerHub,
                       revoked, purged, backupCursor, backupRevoked, backupPurged,
                       decisionRevoked, decisionPurged, committedBy, restoredFromLag>>

OldWriterReconnectAttempt(h, oldHost) ==
  /\ writerRunning[h][oldHost]
  /\ writerGen[h][oldHost] < generation[h]
  /\ writerRunning' = [writerRunning EXCEPT ![h][oldHost] = FALSE]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerGen, durableCursor,
                 durableGen, ackCursor, ownerHub, revoked, purged, backupCursor,
                 backupRevoked, backupPurged, decisionRevoked, decisionPurged,
                 serving, committedBy, restoredFromLag>>

CrossTenantAttempt(h, d) ==
  /\ serving[h]
  /\ ownerHub[d] # None
  /\ ownerHub[d] # h
  /\ UNCHANGED vars

TakeBackup(h) ==
  /\ assignedHost[h] # None
  /\ hostState[assignedHost[h]] = "alive"
  /\ generation[h] > 0
  /\ (backupCursor[h] # durableCursor[h] \/ backupRevoked[h] # revoked[h] \/ backupPurged[h] # purged[h])
  /\ backupCursor' = [backupCursor EXCEPT ![h] = durableCursor[h]]
  /\ backupRevoked' = [backupRevoked EXCEPT ![h] = revoked[h]]
  /\ backupPurged' = [backupPurged EXCEPT ![h] = purged[h]]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerRunning, writerGen,
                 durableCursor, durableGen, ackCursor, ownerHub, revoked,
                 purged, decisionRevoked, decisionPurged, serving, committedBy,
                 restoredFromLag>>

RevokeDevice(h, d) ==
  /\ generation[h] > 0
  /\ ownerHub[d] = h
  /\ ~(d \in decisionRevoked[h])
  /\ decisionRevoked' = [decisionRevoked EXCEPT ![h] = decisionRevoked[h] \cup {d}]
  /\ revoked' = [revoked EXCEPT ![h] = revoked[h] \cup {d}]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerRunning, writerGen,
                 durableCursor, durableGen, ackCursor, ownerHub, purged,
                 backupCursor, backupRevoked, backupPurged, decisionPurged,
                 serving, committedBy, restoredFromLag>>

PurgeData(h) ==
  /\ generation[h] > 0
  /\ ~decisionPurged[h]
  /\ decisionPurged' = [decisionPurged EXCEPT ![h] = TRUE]
  /\ purged' = [purged EXCEPT ![h] = TRUE]
  /\ UNCHANGED <<generation, assignedHost, hostState, writerRunning, writerGen,
                 durableCursor, durableGen, ackCursor, ownerHub, revoked,
                 backupCursor, backupRevoked, backupPurged, decisionRevoked,
                 serving, committedBy, restoredFromLag>>

RestoreToReplacementHost(h, newHost) ==
  /\ assignedHost[h] # None
  /\ LET oldHost == assignedHost[h]
     IN /\ oldHost # newHost
        /\ hostState[oldHost] = "fenced"
        /\ hostState[newHost] = "alive"
        /\ ~serving[h]
        /\ generation[h] < MaxGen
        /\ generation' = [generation EXCEPT ![h] = generation[h] + 1]
        /\ assignedHost' = [assignedHost EXCEPT ![h] = newHost]
        /\ writerRunning' = [writerRunning EXCEPT ![h][newHost] = TRUE]
        /\ writerGen' = [writerGen EXCEPT ![h][newHost] = generation[h] + 1]
        /\ durableCursor' = [durableCursor EXCEPT ![h] = backupCursor[h]]
        /\ durableGen' = [durableGen EXCEPT ![h] = generation[h] + 1]
        /\ restoredFromLag' = [restoredFromLag EXCEPT ![h] =
             IF backupCursor[h] < ackCursor[h] THEN TRUE ELSE restoredFromLag[h]]
        /\ revoked' = [revoked EXCEPT ![h] = backupRevoked[h] \cup decisionRevoked[h]]
        /\ purged' = [purged EXCEPT ![h] = backupPurged[h] \/ decisionPurged[h]]
        /\ serving' = [serving EXCEPT ![h] = TRUE]
        /\ UNCHANGED <<hostState, ackCursor, ownerHub, backupCursor,
                       backupRevoked, backupPurged, decisionRevoked,
                       decisionPurged, committedBy>>

Next ==
  \/ \E h \in Hubs, n \in Hosts : ProvisionHub(h, n)
  \/ \E d \in Devices, h \in Hubs : PairDevice(d, h)
  \/ \E h \in Hubs, n \in Hosts, d \in Devices : WriteCommit(h, n, d)
  \/ \E h \in Hubs :
       \/ DeliverAck(h)
       \/ ReplayLostRange(h)
  \/ \E h \in Hubs, n \in Hosts : CrashWriter(h, n)
  \/ \E h \in Hubs, n \in Hosts : RestartWriterSameHost(h, n)
  \/ \E n \in Hosts : NetworkPartition(n)
  \/ \E n \in Hosts : LoseHost(n)
  \/ \E n \in Hosts : FenceHost(n)
  \/ \E h \in Hubs, n \in Hosts : FenceAndHandoff(h, n)
  \/ \E h \in Hubs, n \in Hosts : OldWriterReconnectAttempt(h, n)
  \/ \E h \in Hubs : TakeBackup(h)
  \/ \E h \in Hubs, d \in Devices : RevokeDevice(h, d)
  \/ \E h \in Hubs : PurgeData(h)
  \/ \E h \in Hubs, n \in Hosts : RestoreToReplacementHost(h, n)

Spec == Init /\ [][Next]_vars

AtMostOneAuthorizedWriter ==
  \A h \in Hubs :
    /\ Cardinality({n \in Hosts : writerRunning[h][n] /\ writerGen[h][n] = generation[h]}) <= 1
    /\ \A n \in Hosts :
         (serving[h] /\ assignedHost[h] = n /\ writerRunning[h][n]) =>
           (writerGen[h][n] = generation[h] /\ hostState[n] \in ServingStates)
    /\ \A n \in Hosts :
         (serving[h] /\ n # assignedHost[h] /\ writerGen[h][n] > 0) =>
           hostState[n] = "fenced"

NoCrossTenantAccess ==
  \A h \in Hubs : \A d \in committedBy[h] : ownerHub[d] = h

NoAckBeyondDurableCommit ==
  \A h \in Hubs : (~restoredFromLag[h]) => ackCursor[h] <= durableCursor[h]

RestorePreservesDecisions ==
  \A h \in Hubs :
    serving[h] =>
      /\ decisionRevoked[h] \subseteq revoked[h]
      /\ (decisionPurged[h] => purged[h])

HandoffAdvancesGeneration ==
  [][\A h \in Hubs :
       assignedHost'[h] # assignedHost[h] =>
         /\ generation'[h] > generation[h]
         /\ writerRunning'[h][assignedHost'[h]]
         /\ writerGen'[h][assignedHost'[h]] = generation'[h]]_vars

Symmetry == Permutations(Hubs) \cup Permutations(Hosts) \cup Permutations(Devices)

====
