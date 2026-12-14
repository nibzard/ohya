---- MODULE ArchivePacking ----
EXTENDS Naturals, FiniteSets

CONSTANTS BlockIDs, Readers, MaxVer, MaxPurges

Sources == {"s1", "s2"}
Events == {1, 2, 3}
Versions == 1..MaxVer
NoBlock == 0

EventSource(e) == IF e \in {1, 2} THEN "s1" ELSE "s2"
EventOffset(e) == IF e = 1 THEN 1 ELSE IF e = 2 THEN 2 ELSE 1
SourceEvents(s) == {e \in Events : EventSource(e) = s}

NoneCandidate == [stage |-> "none", src |-> "s1", members |-> {}, recs |-> {}]
NoCache == [valid |-> FALSE, block |-> NoBlock, recs |-> {}]
ClosedSnapshot == [active |-> FALSE, loc |-> [e \in Events |-> NoBlock], vers |-> [e \in Events |-> 0]]
NoBackup == [taken |-> FALSE, committed |-> {}]

VARIABLES
  committed,
  acked,
  cursor,
  tombstoned,
  curVer,
  live,
  packedLoc,
  blocks,
  candidate,
  snapshots,
  readerCache,
  packingEnabled,
  backup

vars == <<
  committed, acked, cursor, tombstoned, curVer, live, packedLoc,
  blocks, candidate, snapshots, readerCache, packingEnabled, backup
>>

Retained == {e \in committed : EventSource(e) \notin tombstoned}
RetainedOf(s) == Retained \cap SourceEvents(s)
FreeBlocks == {b \in BlockIDs : blocks[b] = {}}
NextFreeBlock == CHOOSE b \in FreeBlocks : \A x \in FreeBlocks : b <= x
BlockReferenced(b) ==
  \/ \E e \in Events : packedLoc[e] = b
  \/ \E r \in Readers : snapshots[r].active /\ \E e \in Events : snapshots[r].loc[e] = b

Init ==
  /\ committed = {}
  /\ acked = {}
  /\ cursor = [s \in Sources |-> 0]
  /\ tombstoned = {}
  /\ curVer = [e \in Events |-> 0]
  /\ live = {}
  /\ packedLoc = [e \in Events |-> NoBlock]
  /\ blocks = [b \in BlockIDs |-> {}]
  /\ candidate = NoneCandidate
  /\ snapshots = [r \in Readers |-> ClosedSnapshot]
  /\ readerCache = NoCache
  /\ packingEnabled = TRUE
  /\ backup = NoBackup

Ingest(e) ==
  LET s == EventSource(e)
      off == EventOffset(e)
  IN /\ e \notin committed
     /\ s \notin tombstoned
     /\ cursor[s] + 1 = off
     /\ committed' = committed \cup {e}
     /\ acked' = acked \cup {e}
     /\ cursor' = [cursor EXCEPT ![s] = off]
     /\ curVer' = [curVer EXCEPT ![e] = 1]
     /\ live' = live \cup {e}
     /\ UNCHANGED <<tombstoned, packedLoc, blocks, candidate, snapshots, readerCache, packingEnabled, backup>>

RetryIngest(e) ==
  /\ e \in committed
  /\ UNCHANGED vars

StartPack(s, M) ==
  /\ packingEnabled
  /\ candidate.stage = "none"
  /\ s \notin tombstoned
  /\ M \subseteq (live \cap SourceEvents(s))
  /\ M # {}
  /\ candidate' = [stage |-> "built", src |-> s, members |-> M, recs |-> {<<e, curVer[e]>> : e \in M}]
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, snapshots, readerCache, packingEnabled, backup>>

VerifyCandidate ==
  /\ candidate.stage = "built"
  /\ candidate' = [candidate EXCEPT !.stage = "verified"]
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, snapshots, readerCache, packingEnabled, backup>>

CommitPack ==
  /\ packingEnabled
  /\ candidate.stage = "verified"
  /\ FreeBlocks # {}
  /\ candidate.src \notin tombstoned
  /\ candidate.members \subseteq live
  /\ candidate.recs = {<<e, curVer[e]>> : e \in candidate.members}
  /\ LET b == NextFreeBlock
     IN /\ blocks' = [blocks EXCEPT ![b] = candidate.recs]
        /\ packedLoc' = [e \in Events |-> IF e \in candidate.members THEN b ELSE packedLoc[e]]
  /\ live' = live \ candidate.members
  /\ candidate' = NoneCandidate
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, snapshots, readerCache, packingEnabled, backup>>

DiscardCandidate ==
  /\ candidate.stage # "none"
  /\ candidate' = NoneCandidate
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, snapshots, readerCache, packingEnabled, backup>>

PurgeSource(s) ==
  /\ s \notin tombstoned
  /\ Cardinality(tombstoned) < MaxPurges
  /\ tombstoned' = tombstoned \cup {s}
  /\ curVer' = [e \in Events |-> IF EventSource(e) = s THEN 0 ELSE curVer[e]]
  /\ live' = live \ SourceEvents(s)
  /\ packedLoc' = [e \in Events |-> IF EventSource(e) = s THEN NoBlock ELSE packedLoc[e]]
  /\ readerCache' = IF readerCache.valid /\ (\E pair \in readerCache.recs : EventSource(pair[1]) = s)
                    THEN NoCache
                    ELSE readerCache
  /\ UNCHANGED <<committed, acked, cursor, blocks, candidate, snapshots, packingEnabled, backup>>

RederiveSourceToLive(s) ==
  /\ s \notin tombstoned
  /\ \E e \in RetainedOf(s) : curVer[e] < MaxVer
  /\ LET nextVer == [e \in Events |-> IF e \in RetainedOf(s) /\ curVer[e] < MaxVer THEN curVer[e] + 1 ELSE curVer[e]]
     IN /\ curVer' = nextVer
        /\ live' = live \cup RetainedOf(s)
        /\ packedLoc' = [e \in Events |-> IF EventSource(e) = s THEN NoBlock ELSE packedLoc[e]]
        /\ readerCache' = IF readerCache.valid /\ (\E pair \in readerCache.recs : EventSource(pair[1]) = s)
                          THEN NoCache
                          ELSE readerCache
        /\ UNCHANGED <<committed, acked, cursor, tombstoned, blocks, candidate, snapshots, packingEnabled, backup>>

RederiveSourceToBlock(s) ==
  /\ s \notin tombstoned
  /\ FreeBlocks # {}
  /\ LET packedSet == {e \in RetainedOf(s) : packedLoc[e] # NoBlock}
         nextVer == [e \in Events |-> IF e \in RetainedOf(s) /\ curVer[e] < MaxVer THEN curVer[e] + 1 ELSE curVer[e]]
         b == NextFreeBlock
     IN /\ packedSet # {}
        /\ \E e \in RetainedOf(s) : curVer[e] < MaxVer
        /\ curVer' = nextVer
        /\ blocks' = [blocks EXCEPT ![b] = {<<e, nextVer[e]>> : e \in packedSet}]
        /\ packedLoc' = [e \in Events |-> IF e \in packedSet THEN b ELSE packedLoc[e]]
        /\ readerCache' = IF readerCache.valid /\ (\E pair \in readerCache.recs : EventSource(pair[1]) = s)
                          THEN NoCache
                          ELSE readerCache
        /\ UNCHANGED <<committed, acked, cursor, tombstoned, live, candidate, snapshots, packingEnabled, backup>>

OpenSnapshot(r) ==
  /\ ~snapshots[r].active
  /\ \E e \in Events : packedLoc[e] # NoBlock
  /\ snapshots' = [snapshots EXCEPT ![r] = [
       active |-> TRUE,
       loc |-> packedLoc,
       vers |-> [e \in Events |-> IF packedLoc[e] # NoBlock THEN curVer[e] ELSE 0]
     ]]
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, candidate, readerCache, packingEnabled, backup>>

LoadBlockCache(r, e) ==
  /\ snapshots[r].active
  /\ LET b == snapshots[r].loc[e]
     IN /\ b # NoBlock
        /\ (~readerCache.valid \/ readerCache.block # b)
        /\ readerCache' = [valid |-> TRUE, block |-> b, recs |-> blocks[b]]
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, candidate, snapshots, packingEnabled, backup>>

CloseSnapshot(r) ==
  /\ snapshots[r].active
  /\ snapshots' = [snapshots EXCEPT ![r] = ClosedSnapshot]
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, candidate, readerCache, packingEnabled, backup>>

GCBlock(b) ==
  /\ blocks[b] # {}
  /\ ~BlockReferenced(b)
  /\ blocks' = [blocks EXCEPT ![b] = {}]
  /\ readerCache' = IF readerCache.valid /\ readerCache.block = b THEN NoCache ELSE readerCache
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, candidate, snapshots, packingEnabled, backup>>

DisablePacking ==
  /\ packingEnabled
  /\ packingEnabled' = FALSE
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, candidate, snapshots, readerCache, backup>>

EnablePacking ==
  /\ ~packingEnabled
  /\ packingEnabled' = TRUE
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, candidate, snapshots, readerCache, backup>>

TakePreCutoverBackup ==
  /\ ~backup.taken
  /\ committed # {}
  /\ tombstoned = {}
  /\ \A e \in committed : curVer[e] = 1
  /\ \A b \in BlockIDs : blocks[b] = {}
  /\ backup' = [taken |-> TRUE, committed |-> committed]
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, candidate, snapshots, readerCache, packingEnabled>>

RollbackRestoreBackup ==
  /\ backup.taken
  /\ committed = backup.committed
  /\ tombstoned = {}
  /\ \A e \in committed : curVer[e] = 1
  /\ \E e \in Events : packedLoc[e] # NoBlock
  /\ live' = backup.committed
  /\ packedLoc' = [e \in Events |-> NoBlock]
  /\ packingEnabled' = FALSE
  /\ candidate' = NoneCandidate
  /\ readerCache' = NoCache
  /\ backup' = NoBackup
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, blocks, snapshots>>

RollbackExport ==
  /\ \E e \in Events : packedLoc[e] # NoBlock
  /\ live' = Retained
  /\ packedLoc' = [e \in Events |-> NoBlock]
  /\ packingEnabled' = FALSE
  /\ candidate' = NoneCandidate
  /\ readerCache' = NoCache
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, blocks, snapshots, backup>>

Restart ==
  /\ (candidate.stage # "none" \/ readerCache.valid \/ \E r \in Readers : snapshots[r].active)
  /\ candidate' = NoneCandidate
  /\ readerCache' = NoCache
  /\ snapshots' = [r \in Readers |-> ClosedSnapshot]
  /\ UNCHANGED <<committed, acked, cursor, tombstoned, curVer, live, packedLoc, blocks, packingEnabled, backup>>

Next ==
  \/ \E e \in Events : Ingest(e) \/ RetryIngest(e)
  \/ \E s \in Sources :
       \/ \E M \in (SUBSET SourceEvents(s)) \ {{}} : StartPack(s, M)
       \/ PurgeSource(s)
       \/ RederiveSourceToLive(s)
       \/ RederiveSourceToBlock(s)
  \/ VerifyCandidate
  \/ DiscardCandidate
  \/ CommitPack
  \/ \E b \in BlockIDs : GCBlock(b)
  \/ \E r \in Readers :
       \/ OpenSnapshot(r)
       \/ CloseSnapshot(r)
       \/ \E e \in Events : LoadBlockCache(r, e)
  \/ DisablePacking
  \/ EnablePacking
  \/ TakePreCutoverBackup
  \/ RollbackRestoreBackup
  \/ RollbackExport
  \/ Restart

TypeOK ==
  /\ committed \subseteq Events
  /\ acked \subseteq Events
  /\ cursor \in [Sources -> 0..2]
  /\ tombstoned \subseteq Sources
  /\ curVer \in [Events -> 0..MaxVer]
  /\ live \subseteq Events
  /\ packedLoc \in [Events -> ({NoBlock} \cup BlockIDs)]
  /\ blocks \in [BlockIDs -> SUBSET (Events \X Versions)]
  /\ candidate \in [stage: {"none", "built", "verified"}, src: Sources, members: SUBSET Events, recs: SUBSET (Events \X Versions)]
  /\ snapshots \in [Readers -> [active: BOOLEAN, loc: [Events -> ({NoBlock} \cup BlockIDs)], vers: [Events -> 0..MaxVer]]]
  /\ readerCache \in [valid: BOOLEAN, block: ({NoBlock} \cup BlockIDs), recs: SUBSET (Events \X Versions)]
  /\ packingEnabled \in BOOLEAN
  /\ backup \in [taken: BOOLEAN, committed: SUBSET Events]

SingleVisibleRepresentation ==
  /\ \A e \in Retained :
       /\ (e \in live) # (packedLoc[e] # NoBlock)
       /\ curVer[e] \in Versions
       /\ packedLoc[e] # NoBlock => <<e, curVer[e]>> \in blocks[packedLoc[e]]
  /\ \A e \in Events \ Retained :
       /\ e \notin live
       /\ packedLoc[e] = NoBlock
       /\ curVer[e] = 0

BlocksSingleSource ==
  \A b \in BlockIDs :
    blocks[b] # {} =>
      /\ \E s \in Sources : \A pair \in blocks[b] : EventSource(pair[1]) = s
      /\ \A p1, p2 \in blocks[b] : p1[1] = p2[1] => p1 = p2

NoPurgedVisible ==
  \A e \in Events : EventSource(e) \in tombstoned => e \notin live /\ packedLoc[e] = NoBlock

AckedImpliesCommittedAndDurable ==
  /\ acked \subseteq committed
  /\ \A e \in acked : EventSource(e) \notin tombstoned => (e \in live \/ packedLoc[e] # NoBlock)

CursorMatchesAcked ==
  \A s \in Sources : cursor[s] = Cardinality(acked \cap SourceEvents(s))

SnapshotsAlwaysReadable ==
  \A r \in Readers :
    snapshots[r].active =>
      \A e \in Events :
        LET b == snapshots[r].loc[e]
        IN b # NoBlock => <<e, snapshots[r].vers[e]>> \in blocks[b]

CacheMatchesBlocks ==
  readerCache.valid =>
    /\ readerCache.block \in BlockIDs
    /\ blocks[readerCache.block] = readerCache.recs

MonotonicSyncAndPurge ==
  [][ /\ committed \subseteq committed'
      /\ acked \subseteq acked'
      /\ tombstoned \subseteq tombstoned'
      /\ \A s \in Sources : cursor[s] <= cursor'[s] ]_vars

PackingPreservesSyncState ==
  [][ (committed = committed' /\ tombstoned = tombstoned' /\ curVer = curVer') =>
        (acked' = acked /\ cursor' = cursor) ]_vars

Spec == Init /\ [][Next]_vars

CandidateResolves == (candidate.stage # "none") ~> (candidate.stage = "none")

IngestionUnblockedWhenPackingDisabled ==
  \A e \in Events :
    ((e \notin committed /\ EventSource(e) \notin tombstoned /\ cursor[EventSource(e)] + 1 = EventOffset(e) /\ ~packingEnabled)
      ~> (e \in committed \/ EventSource(e) \in tombstoned))

LivenessSpec ==
  /\ Init
  /\ [][Next]_vars
  /\ WF_vars(VerifyCandidate)
  /\ WF_vars(DiscardCandidate)
  /\ \A e \in Events : WF_vars(Ingest(e))

====
