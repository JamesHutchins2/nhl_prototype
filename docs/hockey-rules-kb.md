# NHL rules knowledge base for the caller state machine

Reference for engineers designing the game-state model of the live caller application. It describes what the rulebook says happens, and what each rule means for state: score, on-ice strength, penalties in the box and their remaining time, and what a review can still undo.

## 0. Source, edition and how to read this document

**Edition used:** *National Hockey League Official Rules 2026-2027* (© 2026 NHL), the official PDF at `https://media.nhl.com/site/asset/public/ext/2026-27/2026-27Rules.pdf`, downloaded 2026-12-12. Every rule number below was checked against that text. The 2025-2026 edition (`.../ext/2025-26/2025-26Rules.pdf`) was diffed against it to find changes (section 14).

**Verification tags**

| Tag | Meaning |
|---|---|
| (no tag) | Verified against the 2026-27 rulebook text or its reference tables. Rule number is given. |
| **[INFERENCE]** | Not stated in so many words. It follows from the cited rules, and I believe it is correct, but the rulebook does not spell it out. |
| **[UNVERIFIED]** | Could not be verified against the rulebook text (league practice, history, or a gap in the rules). Treat as a question to confirm, not a fact. |

All tagged items are collected in section 15.

**Conventions**

- Times in examples are **elapsed time in the period** (`3:00` = three minutes played), the same convention the rulebook's reference tables use. Broadcast and arena clocks count down; convert at the edge of the system.
- Strength is written as skaters, home v away, for example `5v4`. Goalkeepers are not counted in that notation.
- "H" is the home team and "A" the away team in scenarios. In examples copied from the rulebook tables, "Team A" and "Team B" are the rulebook's own labels.
- "PPG" means a goal scored against a team that is short-handed.

## 1. Terminology traps

Three words mean something different in the rulebook from what the application and most fans mean. Getting these wrong produces wrong state.

### 1.1 "Delayed penalty" has two meanings

| What people say | Rulebook term | Rule | Meaning |
|---|---|---|---|
| "Delayed penalty" (referee's arm is up, play continues) | **Delayed calling** of a penalty; the penalty is **signaled** | 15.1 | An infraction has been seen but the whistle is held until the offending team gains control of the puck. Nothing is on the clock yet. |
| (rarely said) | **Delayed penalty** | 26.1 | A third penalty to a team that already has two players serving. The player goes to the box but his penalty time does **not start** until one of the two running penalties ends. |

This document calls the first a **signaled penalty** (or "delayed call") and the second a **queued penalty** (or "delayed start"). The application's `delayedPenalty` flag is the first one. The redesigned model needs both.

### 1.2 "Short-handed" is a comparison, not a count

Rule 16.2: "Short-handed means that the team is below the numerical strength of its opponent on the ice at the time the goal is scored." A team at four skaters is **not** short-handed if its opponent is also at four. A team can have a player in the box and not be short-handed (coincidental penalties). Every "does a penalty end on this goal" decision uses this definition.

### 1.3 "In the box" is not "on the clock"

A player sitting on the penalty bench does not necessarily reduce his team's strength. Three kinds of penalty put a player in the box without changing strength:

- Misconducts (Rule 22.1): substitute allowed immediately.
- Coincidental penalties that were cancelled against each other (Rule 19): substitutes on the ice, times not shown on the penalty clock (Rule 35.1), players released at the first stoppage after expiry.
- A queued third penalty (Rule 26.1): a substitute keeps the team at three skaters.

Conversely, a penalty can be on the clock while the offender is not in the box: goalkeeper penalties (Rule 27), match penalties (Rule 21.2), bench minors (Rule 17.1), the minor of a minor-plus-misconduct (Rule 22.3), and penalties to injured or ejected players (Rules 8.1, 20.3) are all served by someone else.

**State consequence:** model "penalties running on the clock" (which drive strength and end on goals) separately from "who is physically in the box and when they get out". The pricing model needs the first. The second matters only for reconciling with a feed.

## 2. The core model in one page

These are the invariants everything else refines. Each is justified in the sections that follow.

1. **Strength in regulation and playoff overtime** = `max(3, 5 − n)` skaters, where `n` is the number of that team's penalties currently **running on the clock**. At most two penalties per team run at once; any others are queued (Rule 26.1).
2. Penalties that run on the clock: minor, bench minor, each half of a double-minor, major, match. Misconducts and game misconducts never do. Coincidental penalties that cancelled do not.
3. **A goal ends at most one penalty**, and only a minor-type one (minor, bench minor, or the current half of a double-minor), and only if the team scored on is short-handed, and never on a penalty shot (Rule 16.2).
4. A **signaled** penalty is not on the clock. What happens to it if a goal is scored depends on its type and on whether the offending team is already short-handed (Rules 15.2 to 15.4).
5. The **type and length of a penalty are not known at the moment of the signal**, and sometimes not until a review ends (section 6).
6. **Every goal is provisional** until the next face-off: it can be removed by the Situation Room or by a coach's challenge, and removal can put time back on the clock and restore penalties (section 8). A game-ending overtime goal is provisional in the same way.
7. **Regular-season overtime inverts the strength logic**: a penalty adds a skater to the other team instead of removing one, and strength is only normalised at stoppages (section 10).

## 3. Penalty types

### 3.1 Summary table

| Type | Rule | Time on penalty clock | Team plays short? | Ends on a goal against? | Who sits |
|---|---|---|---|---|---|
| Minor | 16 | 2:00 | Yes | Yes, if short-handed (16.2) | Offender. Goalkeeper's minor: a teammate who was on the ice (27.1) |
| Bench minor | 17 | 2:00 | Yes | Yes, same as a minor (17.2) | Any skater designated by the coach through the captain, not a goalkeeper (17.1) |
| Double-minor | 18 | 4:00, as two consecutive 2:00 minors | Yes | Only the half currently running (Table 12, A1/A2) | Offender |
| Major | 20 | 5:00 | Yes | **No** (20.2) | Offender. If ejected or injured, a substitute must be in the box before it expires (20.3) |
| Match | 21 | 5:00 (15 minutes in the records) | Yes | **No** (15.2, 21.2) | A teammate designated by the coach, immediately (21.2). Offender is ejected and suspended pending review |
| Misconduct | 22 | 10:00, **not** on the penalty clock (35.1) | No (22.3) | Not applicable | Offender. Released at the first stoppage after expiry (22.1) |
| Game misconduct | 23 | None (10 minutes in the records) | No (23.1) | Not applicable | Nobody. Offender is ejected, substitute allowed |
| Penalty shot | 24 | None | No | Not applicable | Nobody (see section 7) |
| Awarded goal | 25 | None | No | Not applicable | Nobody. Score changes without a shot (see section 7) |

### 3.2 Minor (Rule 16)

- Two minutes, no substitute (16.1).
- Terminates early when the opposing team scores **and** the penalized team is short-handed **and** it is serving a minor on the clock. If several minors qualify, the one with the **least time remaining** ends (16.2). Coincidental penalties are excluded from this (16.2, Table 12 header and G4).
- Also terminates on an **awarded** goal (16.2).
- Does **not** terminate on a goal scored on a **penalty shot** (16.2, 24.6).
- If two minors on the same team would end at the same moment, the captain chooses which player returns (16.2, 26.2).

### 3.3 Bench minor (Rule 17)

Identical to a minor for state purposes. Only the server differs. Typical causes: too many men on the ice (74.2), failed coach's challenge (38.8, see 8.3), delay of game by the team (63.3), unsportsmanlike conduct from the bench (75.3), abuse of officials (39.3), illegal substitution (68.2), not ready to start a period (86.2, 86.8). Table 3 lists all of them.

### 3.4 Double-minor (Rule 18)

- Four minutes, served by the offender (18.1). Infractions: butt-ending, head-butting (attempt), high-sticking with injury, spearing (attempt), and the second failed coach's challenge (Table 4).
- **Model it as two consecutive minors.** A goal against in the first two minutes ends the first minor; the second starts at the time of the goal, so exactly 2:00 remains and nobody leaves the box. A goal against in the last two minutes ends the penalty (Table 12, A1 and A2).
- A double-minor that was only **signaled** when the non-offending team scores is cut to a single minor: "announced as a double-minor ... only two minutes would be shown on the penalty time clock" (15.3, 18.2). **State consequence:** a feed may label this penalty "double minor" with a 2:00 duration.

### 3.5 Major (Rule 20)

- Five minutes. Causes the team to be short-handed, but the player does not leave the box when the opponent scores (20.2). Any number of goals can be scored on one major.
- Major plus minor to the **same player** at the same time: the major is served first, then the minor (20.1). During the major nothing ends on a goal; during the trailing minor a goal ends it (Table 12, B1/B2). Exception: when the major is coincidental with an opponent's major, the minor goes on the clock first (20.1), served by a substitute (Table 12 G2, Table 13 example 16).
- Major and minor to **different players** of the same team at the same time: the minor is recorded as the first penalty (26.3).
- Third major to one player in a game: automatic game misconduct (20.4). Many majors carry an automatic game misconduct, some only when the opponent's face or head is injured (20.4, Table 5). The game misconduct does not change strength; the team is still short for five minutes.
- All majors except fighting are reviewed by the referees before play resumes (20.6, see 8.4).

### 3.6 Match penalty (Rule 21)

Ejection plus five minutes short-handed, served by a designated teammate who goes to the box immediately (21.2). Does not end on a goal. Always reviewed by the referees (21.5). For strength purposes it is a major that cannot be served by the offender.

### 3.7 Misconduct (Rule 22) and game misconduct (Rule 23)

- Neither changes strength on its own (22.3, 23.1).
- **Minor plus misconduct to one player:** the team puts a **substitute** in the box to serve the minor; the offender sits for the full twelve minutes. If the opponent scores during the minor, the minor ends and "the misconduct to the originally penalized player shall start immediately" (22.3). A misconduct always starts only after the player's other penalties have been served or washed out (35.1).
- **Major plus misconduct or game misconduct:** the team must have a substitute in the box before the major expires (22.3, 20.3).
- Misconduct to a goalkeeper: served by a teammate who was on the ice (22.2, 27.3).

### 3.8 Penalties to goalkeepers (Rule 27)

| Penalty to goalkeeper | Effect | Rule |
|---|---|---|
| Minor, major, misconduct | Goalkeeper stays in net. Served by a teammate **who was on the ice** when play stopped, chosen by the coach. A player who is himself penalized cannot serve it. | 27.1, 27.2, 27.3 |
| Game misconduct | Goalkeeper ejected, replaced by the backup (or a skater in goalkeeper's equipment). | 27.4 |
| Match | Goalkeeper ejected. Five minutes served by a teammate who was on the ice. | 27.5 |
| Major plus game misconduct, or match, coincidental with an opponent's major or match | Nobody serves it. | 27.2, 27.5 |
| Three majors in a game | Ejected. | 27.2 |

Goalkeeper-only minors include playing the puck in the restricted area behind the net (27.8), playing the puck beyond centre (27.7) and leaving the crease during an altercation (27.6). Strength effect is the same as any minor.

## 4. Signaled penalties (the delayed call)

### 4.1 The signal and when play stops

- If the team **in control of the puck** commits an infraction, the referee whistles **immediately** (15.1).
- If the team **not in control** commits it, the referee raises his arm (the non-whistle arm fully above the head, signal 29.8) and play continues until "the team to be penalized **gains control** of the puck" (15.1).
- "Control of the puck" is defined as "the act of propelling the puck with the stick, hand or feet" (57.3). A touch, a deflection or a save is not control. **[INFERENCE]** that the 57.3 definition is the one applied to 15.1; the definition appears only in the tripping rule.
- Play also stops for any ordinary reason during the delay: a goal, the puck frozen or out of play, an off-side or icing by the non-offending team, an injury, the end of the period. The signaled penalty is then assessed at that stoppage.
- If a player of the offending team deliberately declines to play the puck to run time off, the referee stops play (72.5).
- The non-offending team normally pulls its goalkeeper for a sixth skater during the delay.

**State consequence:** between the signal and the whistle the only known facts are "a penalty is pending against team X" and the time. Type and length are unknown (section 6). No penalty time runs during the delay; the penalty starts at the stoppage.

### 4.2 The non-offending team scores during the delay

The outcome depends on the type of the signaled penalty **and** on why, if at all, the offending team is already short-handed.

| Offending team at the moment of the goal | Signaled minor or bench minor | Signaled double-minor | Signaled major or match |
|---|---|---|---|
| **Not short-handed** (equal strength, or has more skaters) | **Washed out**: not imposed (15.2; Table 12 E6, F15) | One minor washed out; **2:00 served** (15.3, 18.2) | Imposed in full (15.2) |
| **Short-handed by one or more minors or bench minors** | Goal counts. Signaled penalty is **assessed in full**. Instead, the running minor with the least time left **terminates** (15.4; Table 12 D2, F16) | Assessed in full, 4:00. The running minor with least time terminates (Table 12 C5) | Imposed in full. The running minor with least time terminates (15.4, 16.2) |
| **Short-handed only by a major or match** | **Washed out** (15.4 second paragraph; Table 12 G12). Nothing terminates | One minor washed out, 2:00 served **[INFERENCE]** from 15.3 and 15.4 | Imposed in full |

Notes:

- **Several minors signaled against the same team in one delay**, team not short-handed, goal scored: only **one** is washed out. The captain of the offending team chooses which (15.2). The rest are assessed.
- A mix of a signaled minor and a signaled double-minor with a goal: the rulebook does not say which minor the captain may choose. **[UNVERIFIED]**
- "Short-handed" here is decided after setting aside coincidental penalties. In Table 12 G12, Team A has a minor that is coincidental with a Team B minor, plus a major; it is treated as short-handed by the major, so the signaled minor is washed out and nobody returns.
- The non-offending team pulling its goalkeeper for a sixth skater does not make the other team "short-handed". **[INFERENCE]** Numerical strength counts players on the ice including the goalkeeper, so 6 skaters and no goalkeeper against 5 skaters and a goalkeeper is six against six. This is how a washed-out minor at 5v5 is consistent with 15.2 and 15.4.

### 4.3 The offending team "scores" during the delay

- The offending team **cannot score** during a delayed call. A deflection off an offending player, or any physical action by one that puts the puck in, is no goal; play is stopped and the penalty assessed (78.5 (xi)).
- **Exception, the own goal:** if the **non-offending** team shoots the puck into its own net (typically the empty net after pulling the goalkeeper), the goal counts for the offending team (78.5 (xi)). The signaled penalty is still assessed, because 15.2 only cancels a minor when the goal is scored "by the non-offending side". **[INFERENCE]**
- In regular-season overtime this own goal ends the game and the team that was about to be penalized wins (84.2).

### 4.4 More infractions during the same delay

| What happens | Result | Rule |
|---|---|---|
| The offending team commits another infraction | Play continues (it still does not have control). Both penalties are assessed at the stoppage. If a goal is scored first, see 4.2 (one minor washed, captain's choice). | 15.1, 15.2 |
| The non-offending team (in control) commits an infraction | Immediate whistle. Penalties to both teams are assessed at the same stoppage, so the coincidental-penalty rules apply (section 5.2). | 15.1, 19 |
| Infractions after the whistle (scrum) | Assessed at the same stoppage, coincidental rules apply. | 19.5 |
| Linesperson reports a major, match, or injury high-stick the referees missed | Assessed at the stoppage. A goal just scored by the **offending** team is disallowed. For an injury high-stick the linesperson stops play immediately. | 32.4, 78.5 (viii) |

**State consequence:** "pending penalties" must be a list per team, not a boolean. A pending state on both teams at once is legitimate but short-lived, because the second infraction (by the team in control) stops play.

## 5. Several penalties at once

### 5.1 Stacking, the three-skater minimum and queued penalties (Rule 26)

- A team never has fewer than three skaters. If a third player is penalized while two teammates' penalties are running, he goes to the box at once, a substitute takes his place on the ice, and his penalty time **does not start** until one of the two running penalties ends (26.1).
- While three are in the box under this rule, nobody returns during play unless the team is "entitled to have more than four players on the ice" (four skaters plus the goalkeeper is five players). Players come out **in order of expiry**, one slot at a time; anyone left over waits for a stoppage (26.2).
- When a goal ends one of the two running penalties, the queued penalty starts at the time of the goal (Table 12, D1 and D2).

Worked example (Table 12, D1): A15 minor at 3:00, A23 minor at 3:30, A6 minor at 4:00 (queued).

| Time | Event | Running on clock | Strength (A's skaters) |
|---|---|---|---|
| 4:00 | A6 penalized | A15 (1:00 left), A23 (1:30 left); A6 queued | 3 |
| 4:30 | Goal against A | A15 ends. A6 starts (until 6:30). A23 (1:00 left) | 3 |
| 5:00 | Goal against A | A23 ends (it had 0:30 left; A6 had 1:30) | 4 |
| 5:30 | Goal against A | A6 ends | 5 |

### 5.2 Coincidental penalties (Rule 19)

When penalties are assessed to **both teams at the same stoppage**, equal numbers of equal-length penalties are cancelled for strength purposes. The cancelled penalties are served in full, with substitutes on the ice, are not shown on the penalty clock, and the players are released at the first stoppage after expiry (19.1, 19.2, 35.1). They are ignored when deciding whether a third penalty must be queued (19.1). "Coincident penalties must always be served in their entirety" (Table 12 note): they never end on a goal.

Procedure (19.5): cancel as many majors and match penalties as possible, then cancel as many minors, bench minors and double-minors as possible. Whatever is left over goes on the clock.

**The 4-on-4 rule and when it does not apply**

| Situation at the stoppage | Result | Source |
|---|---|---|
| Exactly **one minor to one player on each team**, and no other penalty on the clocks | **4v4** for two minutes. Both penalties are on the clock, no substitution. | 19.1, Table 13 ex. 32 |
| Same, plus misconducts to either or both | Still 4v4. A player with 2+10 sits twelve minutes and his team puts another player in the box to come out when the minor ends. | 19.1, Table 13 ex. 30, 31 |
| One minor each, but a penalty is **already on the clock** (either team) | Substitution: strength does **not** change. The two minors are off the clock. | 19.1, Table 12 G3, G9 |
| **Double-minor against double-minor** | Full strength, **5v5**. | Table 13 ex. 3 |
| Two minors each (multiple players) | Full strength, 5v5. | 19.1 fourth paragraph, Table 13 ex. 2 |
| Major each (for example a fight) | Full strength, 5v5. Never 4v4. | 19.2, Table 13 ex. 9 |
| Minor to A, double-minor to B | One minor each cancels. B is short one skater for two minutes, served by an extra B player. | Table 13 ex. 1 |
| Minor to A, major to B (not last five minutes) | Not equal, nothing cancels. Both on the clock: 4v4 for two minutes, then A has a 5v4 power play for three. | Table 12 G6 (both penalties on the clock); contrast 19.4 |
| Minor (or double-minor) to A, major to B, **last five minutes of regulation or any overtime** | Only the **differential** goes on the clock: B is short for 3:00 (or 1:00), "served in the same manner as a major penalty" (does not end on a goal). | 19.4, Table 13 ex. 19, 20 |
| Regular-season overtime, one minor each | Stay **3v3**. | 84.3 |

**Captain's choice.** When one team has more penalties of a kind than the other, the captain of that team chooses which of its penalties is cancelled and which goes on the clock, at the time of assessment (35.5; Table 12 H1, H6 to H9; Table 13 ex. 5, 7, 8). Two consequences for state:

- The on-ice strength can itself be a choice. Table 13 example 7: A3 double-minor and A5 minor against B10 minor. Team A may play **one short for four minutes** or **two short for two minutes**.
- Which player's penalty is on the clock decides which penalty a later goal ends. The caller cannot derive this; it has to be entered or taken from the feed.

**Coincidental minors served at 4v4 do not end on a goal.** Table 12 G4: A15 and B12 minors at 3:00 (4v4); A23 minor at 3:30 (3v4); goal against A at 4:30. A23 returns, not A15, although A15 has less time left. Table 12 G5: same start, but A23 gets a major; goal against A; **nobody** returns, because the only penalty making A short-handed is a major.

### 5.3 Which penalty ends when a goal is scored

This is the algorithm implied by Rule 16.2 and Table 12. Apply it to every goal that is not a penalty-shot goal.

1. Let X be the team scored on. If X is **not** below its opponent's numerical strength at the time of the goal, nothing ends (Table 12 E1, E2, E3).
2. Collect X's penalties that are **running on the clock** and are minor-type: a minor, a bench minor, the current half of a double-minor, or the trailing minor of a major-plus-minor once the major is finished. Exclude queued penalties. Exclude majors and match penalties. Exclude coincidental minors assessed at the same stoppage as an opponent's equal penalty (5.2).
3. If the set is empty, nothing ends (X is short-handed only by a major, a match, or coincidental penalties).
4. Otherwise the one with the **least time remaining** ends. On a tie the captain chooses (Table 12 C9, H3).
5. If the ended penalty was the first half of a double-minor, the second half starts now with 2:00 (nobody returns). If a penalty was queued behind it, the queued penalty starts now.
6. If a misconduct was stacked behind the ended minor, the misconduct starts now (22.3).

Selected rows of Table 12 as test vectors (goal is against Team A in each):

| Ref | Penalties (time assessed) | Goal at | Result |
|---|---|---|---|
| A1 | A15 2+2 (3:00) | 4:30 | Nobody returns. First minor ends; second runs 4:30 to 6:30 |
| A2 | A15 2+2 (3:00) | 5:30 | A15 returns |
| B1 | A15 5+2 (3:00) | 4:30 | Nothing ends (major served first) |
| B2 | A15 5+2 (3:00) | 8:30 | A15 returns (major done, minor ends) |
| C2 | A15 2 (3:00), A23 5 (4:00) | 4:30 | A15 returns |
| C3 | A15 5 (3:00), A23 2 (4:00) | 4:30 | A23 returns |
| C4 | A15 2+2 (3:00), A23 2 (4:00) | 4:30, then 5:30 | 4:30: nobody returns, A15's first minor ends. 5:30: A23 returns (0:30 left against A15's 1:00) |
| C8 | A15 5+2 (3:00), A23 2 (6:00) | 8:00 | Both return: A23's minor expired at 8:00 and the goal ends A15's trailing minor |
| E1 | A15 2 (3:00), B12 2 (3:30) | 4:30 | Nobody returns, teams are equal |
| F1 | A15 2 (3:00), B12 2 (3:30), A23 2 (4:00) | 4:30 | A15 returns |
| F6 | A15 5 (3:00), B12 5 (3:30), A23 2 (4:00) | 4:30 | A23 returns |
| G4 | A15 2 and B12 2 (3:00), A23 2 (3:30) | 4:30 | A23 returns (A15's is coincidental) |
| G5 | A15 2 and B12 2 (3:00), A23 5 (3:30) | 4:30 | Nobody returns |
| G6 | A15 2 and B12 5 (3:00), A23 5 (3:30) | 4:30 | A15 returns |
| G15 | A15 2+2 and B12 2 (3:00) | 3:30 | The extra minor (served by a Team A substitute, on the clock) ends. A15's own remaining minor is coincidental, starts at 3:30, and does not affect strength |
| H10 | A15 2 and B12 2 (4:00), A23 2+2 (4:30) | 5:00 | Nobody returns. A23's first minor ends, second starts |

### 5.4 Order of expiry and release

- A penalty on the clock ends when its time runs out or a goal ends it. The player returns at once if his team is entitled to another skater.
- Coincidental (off-clock) penalties and misconducts: the player leaves the box at the **first stoppage after** expiry (19.1, 22.1).
- With three or more in the box: see 5.1.
- A major to an ejected or injured player with no substitute in the box at expiry: the team keeps playing one skater down until the next stoppage, but is "not officially considered short-handed" (20.3). A goal against in that window therefore ends nothing, and the team may not ice the puck.
- A player who leaves the box early gets an additional minor after his unexpired time (70.4). A goal scored by his team while he is illegally on the ice is disallowed (68.5, 70.9).

## 6. When the length or type is unknown at the time of the call

This is the central design problem. The list below covers every situation found in the rulebook in which the caller cannot know the penalty when the arm goes up, or even at the whistle.

| # | Situation | Possible outcomes | When it resolves | Rule |
|---|---|---|---|---|
| 1 | **Any signaled penalty.** The raised arm carries no information about type. | Minor, bench minor, double-minor, major, match, penalty shot, or several of these | At the stoppage, when the referee announces it; sometimes only after an officials' conference | 15.1 |
| 2 | **High-sticking** | Minor (any contact above the shoulders), double-minor (injury, "drawing blood or otherwise"), match (deliberate injury). The double-minor may then be **rescinded entirely** on referee video review, for example if the stick belonged to a teammate | Injury check at the stoppage, then optional review, before play resumes. **[UNVERIFIED]** that an upgrade from 2 to 4 can never happen after the next face-off; the rulebook is silent | 60.2, 60.3, 60.4 |
| 3 | **Head-butting, butt-ending, spearing** | Double-minor (attempt), major plus game misconduct (contact), match (injury) | Announcement; major and match are then reviewed | 47, 58, 62 |
| 4 | **Minor or major at the referee's discretion** ("based on the degree of violence"): boarding, charging, checking from behind, clipping, elbowing, kneeing, cross-checking, slashing, hooking, interference, goalkeeper interference | Minor, major, major plus game misconduct, match | Announcement, then review if major or match | 41 to 45, 50, 55, 56, 59, 61, 69.2, Table 5 |
| 5 | **Illegal check to the head** | Minor or match only; there is no major | Announcement | 48.2, 48.3, 48.5 |
| 6 | **Major under referee review** (every major except fighting) | Confirmed (5:00), **reduced to a lesser penalty** (in practice a minor, 2:00, which then behaves as a minor), or **rescinded** (nothing) | During the same stoppage | 20.6 |
| 7 | **Match penalty under referee review** | Confirmed, reduced to a lesser penalty, rescinded | During the same stoppage | 21.5 |
| 8 | **Fight or scrum** | Coincidental majors (no strength change); plus an **instigator** (extra minor, a 5v4 for the other team, plus misconduct or game misconduct); aggressor; third man in (game misconduct); or just roughing minors in any combination | After the officials sort it out, often a long conference | 46.11, 46.12, 46.14, 46.16, 51 |
| 9 | **Any both-teams stoppage** | The on-ice result depends on cancellation and sometimes on the captain's choice (one short for four, or two short for two) | Announcement | 19.5, 35.5, Table 13 |
| 10 | **Minor against minor, or minor against nothing** (the "matching embellishment" call) | 5v4, or 4v4 if the fouled player is also penalized for diving | Announcement | 64, 19.1 |
| 11 | **Foul on a breakaway** | Minor (or more), **penalty shot**, or, into an empty net, an **awarded goal** | Announcement after the delayed whistle | 24.8, 25, 57.3, 57.4 |
| 12 | **Penalty that cannot be served in full** (deliberately displacing the net, deliberate illegal substitution, late in regulation or in overtime) | Penalty shot instead of the minor | Announcement | 63.6, 74.4 |
| 13 | **Puck over the glass** | Minor, or nothing after the officials confer; if called, it can be removed by a coach's challenge, and a failed challenge adds a second penalty | Conference, then challenge | 63.2 (iii), 38.2 (d), 38.12 |
| 14 | **Goalkeeper interference on a scoring play** | Goal; no goal; no goal plus a minor or major to the attacker | Announcement, then possible challenge | 69, Table 14 |
| 15 | **Coach's challenge pending** | No penalty (success), bench minor 2:00 (first failure), **double-minor 4:00** (any later failure by that team in the game) | End of the review | 38.8 |
| 16 | **Abuse of officials after a call** | The same player's penalty grows: an added minor, then a misconduct, then a game misconduct | Any time before play resumes | 39.2 to 39.5 |
| 17 | **Injury discovered** | A major acquires a game misconduct (injury to face or head). No clock effect, but the player is gone | Announcement | 20.4, Table 5 |
| 18 | **Signaled penalty and a goal on the same play** | Whether the penalty is washed out depends on its type, which may not yet be known (4.2) | Announcement after the goal | 15.2 to 15.4 |

**Instigator combinations** (46.11, 46.12), since they change strength when a plain fight does not:

| Call | Penalties to the instigator | Strength effect |
|---|---|---|
| Fight, no instigator | 5 each | None (coincidental majors) |
| Instigator | 2 + 5 + 10 | Opponent gets a 2:00 power play. The minor goes on the clock first, served by a substitute (20.1). It ends on a PPG (Table 12 G2) |
| Instigator, second time in the game | 2 + 5 + game misconduct | Same 2:00 |
| Instigator and aggressor | 2 + 5 + 10 + game misconduct | Same 2:00 |
| Instigator in the last five minutes of regulation or in overtime | 2 + 5 + game misconduct | Same 2:00 |

**State consequence:** a pending penalty needs a status that can move through at least `signaled → announced (provisional) → under review → final`, with its type and length mutable until `final`, and it must be removable (rescinded) without having been served. A goal recorded while the penalty is still `signaled` needs its penalty-side effect deferred until the type is known (row 18).

## 7. Penalty shots and awarded goals

### 7.1 When a penalty shot is awarded

| Situation | Rule |
|---|---|
| Player on a breakaway fouled from behind (tripping, hooking, holding, slashing, and so on). All four must hold: foul in the neutral or attacking zone; from behind; reasonable scoring chance denied; no defender between him and the goalkeeper | 24.8, 57.3 |
| Defender other than the goalkeeper falls on, holds or gathers the puck **in the goal crease** | 63.6, 67.4 |
| Defending team throws a stick or object at the puck or puck carrier in its defending zone (if no goal results on the play), or at a player on a breakaway | 53.7, 56.6 |
| Player on a breakaway interfered with by a player who entered the game illegally | 68.3, 70.7 |
| Deliberately displacing the goal, or deliberate illegal substitution, when the minor could not be served in full in regulation, or at any time in overtime | 63.6, 74.4 |
| Goalkeeper deliberately displaces the goal during a breakaway | This is an **awarded goal**, not a shot (63.7) |

The referee holds the whistle until the fouled team loses possession (57.3). If the fouled team **scores on that play**, there is no penalty shot (53.7; 57.3 second paragraph). What then happens to the underlying penalty:

- Offending team already short-handed by a minor: the infraction "shall be assessed as a minor (double-minor, major or match) penalty and the first of the minor penalties already being served shall automatically terminate" (15.4 third paragraph).
- Offending team not short-handed: the minor is washed out under 15.2. **[INFERENCE]**

### 7.2 Clock and strength

- The game clock and all penalty clocks are stopped. "The time required for the taking of a penalty shot shall not be included in the regular playing time or overtime" (24.7).
- A penalty shot is taken even if time in the period expired during the delayed whistle (24.7).
- Strength does not change. Penalties already running keep exactly the time they had.
- **No penalty ends on a penalty-shot goal** (16.2, 24.6). A team that was short-handed before the shot is still short-handed after it, with the same time left.

### 7.3 What happens to the penalty for the foul (Rule 24.6)

| Underlying infraction | Shot scored | Shot missed |
|---|---|---|
| Minor | No penalty | No penalty |
| Double-minor, or a minor plus another minor on the same play | 2:00 served | 2:00 served |
| Major, match or misconduct | Imposed | Imposed |

### 7.4 Is there an option to take the minor instead?

**No, not in the NHL.** The 2026-27 rulebook contains no provision letting the non-offending team decline a penalty shot in favour of a power play; Rule 24 was read in full and the text searched for "option", "decline" and "elect". Do not model that choice for NHL games. Such an option exists or has existed in some other rule codes. **[UNVERIFIED]** for those codes; they were not checked.

### 7.5 Outcome states

| Outcome | State change | Rule |
|---|---|---|
| Goal | Score +1. Centre-ice face-off. No penalty ends. | 24.5, 24.6 |
| No goal (save, miss, puck stops, rebound) | No score change. Face-off in the end where the shot was taken. | 24.2, 24.5 |
| Re-take | Goalkeeper left the crease early or committed a foul and the shot failed; opposing bench interfered; spectator interference; net dislodged accidentally with the outcome unclear. The same shot is taken again. | 24.4 |
| Goal **awarded** without a completed shot | Goalkeeper throws his stick or deliberately dislodges the net; or dislodges it accidentally and the referee judges the puck would have gone in. | 24.4, 25.4 |
| Goal **disallowed** | Shooter's bench interferes with the goalkeeper: no goal plus a bench minor to the shooting team. Illegal move (spin-o-rama, double tap, puck above shoulders): no goal. | 24.2, 24.4 |
| Reviewed | The Situation Room reviews every potential goal on a penalty shot. | 37.3 (j) |
| Shot not taken | Two penalty shots awarded to one team at the same stoppage and the first one scores: the second is not taken and that infraction is penalized normally. | 24.6 |

Who shoots: the fouled player, or any player who was on the ice chosen by the captain when no specific player was fouled (24.3). The defending team may change goalkeepers for the shot (24.2).

### 7.6 Awarded goals (Rule 25)

A goal is added to the score with no shot. Play stops immediately.

| Situation | Rule |
|---|---|
| Goalkeeper **off the ice** for an extra attacker, and an attacker with possession in the neutral or attacking zone and no defender between him and the goal is fouled (tripping and other fouls from behind, interference by someone not legally on the ice, thrown stick, illegal substitution, falling on the puck in the crease, leaving obstacles in the net) | 25.1, 25.3, 53.8, 56.7, 57.4, 67.5, 68.4, 70.8, Table 10 |
| Goalkeeper **on the ice**: a defender or the goalkeeper displaces the goal post, deliberately or accidentally, when the attacker had an imminent scoring chance and the puck would have gone in | 25.2, 63.7 |
| During a penalty shot (see 7.5) | 25.4 |

State consequences:

- An awarded goal counts as a goal for the minor-termination rule: "This rule shall also apply when a goal is awarded" (16.2). A short-handed defending team has its minor with the least time ended.
- The minor for the foul itself is not served, by the same logic as a goal on a delayed call. **[INFERENCE]** from 15.2; the rulebook does not state it for awarded goals. Majors and match penalties are imposed.
- If the goalkeeper is on the ice the result of a breakaway foul is a penalty shot, never an awarded goal (57.3 last paragraph).

## 8. Video review

There are four distinct mechanisms. They differ in who starts them, what they attach to, and what they can change.

### 8.1 Overview

| Mechanism | Started by | Attaches to | Can it add a penalty? | Rule |
|---|---|---|---|---|
| Situation Room goal review | The league, on **every** goal and on missed potential goals | A goal or a no-goal (a puck that may have gone in) | No | 37.2, 37.3 |
| Coach's challenge | A team's coach, before the next face-off | A goal, a no-goal for goalkeeper interference, or a puck-over-glass minor | Only the delay-of-game penalty for failing | 38 |
| League-initiated challenge review | The Situation Room, in the last minute of the third period and all overtime | The same goal scenarios as a coach's challenge | No, there is nobody to penalize | 38.3, 78.6 |
| Referee review of own penalty call | The referees | A major (not fighting), a match penalty, or a high-sticking double-minor | No, it can only confirm, reduce or remove | 20.6, 21.5, 60.3 |

A review must finish before play resumes: "No goal may be awarded (or disallowed) as a result of a Video Review once play has resumed" (37.2). **State consequence:** the drop of the puck is the commit point. Before it, the last goal and the last penalty call are provisional. After it, they are final.

### 8.2 Situation Room reviews (Rule 37)

What is reviewable (37.3): (a) puck crossing the goal line; (b) puck in the net before the frame was dislodged; (c) puck in the net before or after time expired at the end of a period; (d) distinct kicking motion; (e) puck directed, batted or thrown in other than with the stick; (f) puck deflected in off an official; (g) puck struck with a stick above the crossbar; (h) puck entering through the mesh or under the frame; (i) puck entering as the culmination of a continuous play despite a whistle for losing sight of it; (j) every potential goal on a penalty shot or shootout attempt.

| Case | Outcomes | Rollback required |
|---|---|---|
| Goal called on the ice, reviewed | **Stands**, or **disallowed** with the reason announced | If disallowed: score −1; undo everything the goal caused (ended minor restored, washed-out signaled penalty assessed **[INFERENCE]**). Play was already stopped at the goal, so no clock change |
| **Missed goal**: play continued, the review is done at the next stoppage, or the Situation Room sounds the horn to stop play | **Goal counts**: "the clock (including penalty time clocks, if applicable) shall be re-set to the time the goal was scored". **No goal**: "no adjustment to the time clock(s) will be made" | If the goal counts: score +1 dated at the earlier time; game clock and penalty clocks put back; everything that happened in the interval is void except penalties (see below). A penalty "in the process of being called" reverts to that time too (35.8) |
| Missed goal by team A, then team B scores before the stoppage | A's goal counts: **B's goal is erased**. A's puck went in illegally (for example kicked): **neither** goal counts, and the clock is still re-set to the time of A's apparent goal. A's puck never went in: B's goal stands, no clock change | As described. "Only one goal can be awarded at any stoppage of play" (37.2, 78.5 (vii)) |
| Penalties in the interval between a missed goal and the stoppage | Assessed normally, **except** a minor against the team that was scored on, which the goal nullifies (16.2, 18.2 logic). Infractions after the whistle are served whatever the review decides | Add them at the re-set time |
| End-of-period goal | Goal counts or not depending on whether the puck was in before time expired. Teams stay at their benches until the review ends | The period is not over for state purposes until this resolves |
| Clock dispute | The Situation Room sets the correct time | See 11.3 |

### 8.3 Coach's challenge (Rule 38)

**What can be challenged (38.2)**

| | Scenario | Who challenges | Original call |
|---|---|---|---|
| (a) | **Off-side** leading to a goal | Defending team | GOAL |
| (b) | **Missed game stoppage** in the offensive zone leading to a goal (hand pass, high-sticking the puck, puck out of bounds). Not a missed judgment penalty. Puck hitting the spectator netting unnoticed is excluded | Defending team | GOAL |
| (c)(i) | **Goalkeeper interference**, goal should have been disallowed | Defending team | GOAL |
| (c)(ii) | Goalkeeper interference, goal was wrongly disallowed | Attacking team | NO GOAL |
| (d) | **Delay of game, puck over the glass** minor (63.2 (iii)), claiming the puck was deflected. Can only remove a penalty, never create one; a non-call cannot be challenged | Penalized team | Minor assessed |

Constraints: (a) and (b) only apply if the puck did not leave the attacking zone between the missed infraction and the goal (38.9, 38.10). The standard is "conclusive and irrefutable"; otherwise the call on the ice stands (38.1). One challenge per team per stoppage (38.4). No time-out is required and there is no limit on the number of challenges; the penalty escalates instead. The Situation Room first decides the goal is otherwise good under Rule 37; if that review removes the goal the challenge "will have been deemed not to have been made" and costs nothing (38.3).

**Not available** in the final minute of the third period or at any time in overtime, regular season and playoffs. In that window the Situation Room initiates the same reviews itself (38.3, 38.6) and no penalty can result.

**Outcomes and rollback**

| Challenge | If successful | If unsuccessful |
|---|---|---|
| (a) Off-side, (b) missed stoppage | Goal disallowed. **Clock re-set to the time of the missed infraction**, which can be well before the goal. Face-off where it would have been. Penalties assessed between the missed infraction and the goal are **still served**, recorded at the re-set time. A foul that would have produced a **penalty shot** in that interval becomes a minor or major instead (38.7, new wording in 2026-27) | Goal stands. Challenging team gets a **2:00 minor for delay of game**; **4:00 double-minor** if that team has already had an unsuccessful challenge in the game (38.8) |
| (c)(i) Goalkeeper interference, GOAL | Goal disallowed. Face-off in the neutral zone. No clock re-set is prescribed. The review cannot be used to assess an interference penalty (38.7) | Same penalty as above |
| (c)(ii) Goalkeeper interference, NO GOAL | **Goal allowed.** Centre-ice face-off (38.7) | Same penalty, to the attacking team |
| (d) Puck over glass | Minor **rescinded**; face-off in the defending zone (38.12) | "An additional minor penalty (or double-minor penalty, as appropriate) will be assessed (in addition to the existing delay of game penalty)" (38.2 (d)). Two separate penalties to one team from the same stoppage, so the opponent has a two-skater advantage **[INFERENCE]** |

Notes on the failed-challenge penalty:

- The rulebook says "the team ... shall be assessed a minor penalty (2:00) for delaying the game" (38.8). It behaves as a bench minor: on the clock, ends on a PPG, served by a designated skater. **[UNVERIFIED]** that the rulebook formally classes it as a "bench minor"; Table 3 (bench minors) does not list it, while Table 4 lists "Delay of game (coach's challenge)" among the double-minors.
- The state machine needs a **per-team count of unsuccessful challenges** for the game.
- A failed challenge of a goal means the team that has just been scored on is now short-handed as well. If the goal was a PPG that released a penalized player, the team goes straight back to being short-handed.

**What must be rolled back when a goal is overturned**

1. Score −1, and the goal's scorer and assists removed.
2. Game clock put back to the time of the missed infraction (off-side and missed stoppage). The rulebook says "the clock"; **[INFERENCE]** that running penalty clocks are put back by the same amount, as Rule 37.2 states explicitly for Situation Room reviews.
3. A minor that **ended because of the goal** is restored with the time it had at the re-set point. **[INFERENCE]**: the goal no longer exists, so 16.2 never applied.
4. A signaled minor that was **washed out by the goal** is now assessed. **[INFERENCE]** from 15.2 (the minor is only cancelled when "a goal is scored") together with 38.7 (penalties in the interval are still served). This means a team can win its challenge and still end up short-handed.
5. A double-minor that was cut to 2:00 by the goal reverts to 4:00. **[INFERENCE]**
6. A queued penalty that started because the goal ended another one reverts to queued. **[INFERENCE]**
7. Anything the goal ended in a wider sense: the period, or the game in overtime (10.4).

### 8.4 Referee review of penalties

| Review | Mandatory? | Outcomes | Rule |
|---|---|---|---|
| Any **major** except fighting | Yes, "Referees shall review all plays" | (i) confirm; (ii) reduce to a lesser penalty; (iii) rescind altogether | 20.6 |
| Any **match** penalty | Yes | (i) confirm; (ii) reduce to a lesser penalty; (iii) rescind altogether | 21.5 |
| **Double-minor for high-sticking** | Optional | Confirm or **rescind**, "in particular, whether the stick causing the apparent injury was actually the stick of the Player being penalized". The text offers no "reduce to a minor" outcome **[UNVERIFIED]** whether officials ever leave a single minor in place | 60.3 |

The referees conduct these themselves on a tablet at ice level; the Situation Room only supplies video.

State consequences:

- The review happens at the same stoppage, before the penalty starts running. Nothing has to be un-served; the penalty's type and length change, or it disappears.
- A major reduced to a minor becomes a penalty that **ends on a PPG**. A match reduced to a major or minor loses the ejection.
- A rescinded penalty changes the resulting strength, and can change the outcome of coincidental cancellation at that stoppage.
- If a goal was scored during the delayed call of a penalty later reduced from major to minor, 15.2 would wash the minor out. **[UNVERIFIED]**: logical, but the rulebook does not address the combination.

### 8.5 What each review attaches to

| Attaches to | Reviews that can touch it | Possible final states |
|---|---|---|
| A **goal** (called GOAL) | Situation Room (37.3); coach's challenge (a), (b), (c)(i); league-initiated equivalent | Stands; overturned (with or without clock re-set); stands plus delay-of-game penalty to the challenger |
| A **no-goal** (puck in net, waved off for goalkeeper interference) | Coach's challenge (c)(ii) | Stays no-goal (plus penalty to challenger); becomes a goal |
| A **non-call** (puck may have crossed the line, play continued) | Situation Room only | Goal awarded with clock re-set and the interval voided; or nothing |
| A **penalty** | Referee review (major, match, high-stick double-minor); coach's challenge (d) for puck over glass | Confirmed; reduced; rescinded; confirmed plus an added penalty (failed challenge (d)) |
| The **clock** | Situation Room (37.6) | Time put back on the game and penalty clocks |

Reviews can **chain** at one stoppage: the Situation Room confirms the puck went in, then a coach challenges off-side, and separately the referees review a major from the same play. Model reviews as separate objects each attached to one goal or one penalty, not as a single "under review" flag.

## 9. Goals

### 9.1 What a goal does

| Effect | Condition | Rule |
|---|---|---|
| Score +1, clock stops, centre-ice face-off | Always | 34.1, 78 |
| Ends one minor-type penalty of the team scored on | That team is short-handed and has a non-coincidental minor running; the one with least time (5.3) | 16.2 |
| Starts a queued penalty or the second half of a double-minor | If the ended penalty had one behind it | Table 12 |
| Washes out a signaled minor, or half a signaled double-minor | Scored by the non-offending team, offending team not short-handed by a minor (4.2) | 15.2 to 15.4, 18.2 |
| Ends the game | Any goal in overtime | 84.1, 84.5 |
| Nothing ends | Goal on a **penalty shot**; goal against a team short-handed only by a major or match; goal at equal strength; short-handed goal | 16.2, 20.2 |

A goal is credited by the in-arena scorer, and scorer and assists can be changed later (78.1). Scorer changes do not affect state.

### 9.2 Short-handed goals

A goal scored **by** the short-handed team ends nothing: the team scored on is not short-handed. If a penalty was signaled against the power-play team and the short-handed team scores, the signaled minor is washed out under 15.2 (Table 12 F15).

### 9.3 Empty net and extra attacker

- A team may replace its goalkeeper with a sixth skater at any time. It is done routinely on a delayed call against the opponent and when trailing late.
- Track "goalkeeper pulled" as a flag **separate from penalty strength**. Pulling the goalkeeper does not make the other team short-handed, and a short-handed team that pulls its goalkeeper (five skaters, no goalkeeper, against five skaters and a goalkeeper) is still below its opponent's numerical strength, so an empty-net goal against it ends its minor. **[INFERENCE]** from the wording of 16.2; the rulebook gives no explicit example.
- Fouls against an attacker bearing down on an empty net produce an **awarded goal** (7.6).
- Regular-season overtime: a team that pulls its goalkeeper and loses forfeits the point it earned for the tie, unless the goalkeeper was pulled on a delayed call (84.2). A goalkeeper pulled in regular-season overtime may only return at a stoppage (74.5, 84.2).
- The offending team cannot score during a delayed call, except by the non-offending team's own goal (4.3).

### 9.4 Disallowed goals (Rule 78.5)

A goal is disallowed when: (i) directed, batted or thrown in other than with a stick; (ii) kicked with a distinct kicking motion; (iii) deflected in directly off an official; (iv) an ineligible player is on the ice; (v) an attacker interfered with the goalkeeper in the crease; (vi) struck with a stick above the crossbar; (vii) video review confirms a goal at the other end on the same play; (viii) **a linesperson reports a double-minor for high-sticking, a major or a match penalty against the scoring team**; (ix) the goalkeeper was pushed into the net with the puck; (x) the net was displaced; (xi) scored by the offending team during a delayed call; (xii) the referee deemed play stopped before the puck entered, even without a whistle; (xiii) anything else not covered by the rules.

Further cases elsewhere: a goal by a team with **too many men** on the ice before the whistle (74.2); a goal while a penalized player of the scoring team is **illegally on the ice** after leaving the box early, including through the timekeeper's error (68.5, 70.9).

**State consequence:** a wave-off on the ice and an overturn after review are the same transition (the goal ceases to exist) but arrive differently: the first usually never reaches the caller as a goal, the second arrives as a goal followed by a retraction. Both may come with a penalty to the attacking team (goalkeeper interference, too many men, the reported major).

## 10. Overtime and shootout

### 10.1 Regular season: 3-on-3 (Rule 84.1 to 84.3)

- One period of **at most five minutes**, three skaters and a goalkeeper each, sudden death. About two minutes after regulation ends; no intermission on the clock; teams change ends.
- **A team never has fewer than three skaters.** A penalty therefore adds a skater to the **other** team (84.3):

| Penalties running (after cancelling coincidentals) | Strength |
|---|---|
| None | 3v3 |
| One on team X | X has 3, opponent has **4** |
| Two on team X, none on the opponent | X has 3, opponent has **5** |
| One each, assessed at **different** times | 3v3 (Table 16) |
| Two on X, one on the opponent | X has 3, opponent has 4 (Table 16) |
| One minor each at the **same** stoppage, nothing else running | 3v3, players sit, released at first stoppage after expiry (84.3) |
| Third penalty to a team with two running | Queued, as in regulation (26.1) |

  General rule **[INFERENCE]** from 84.3 and Tables 15 and 16: with `a` and `b` penalties running, the team with more penalties has 3 skaters and the other has `3 + |a − b|`, capped at 5.

- **Strength drifts between stoppages.** When a penalty expires during play the player steps out of the box, so the count goes **up**, not back to the table value. A 4v3 becomes 4v4; a 5v3 becomes 5v4 and then 5v5. "Once player strength reaches 5 on 4 or 5 on 5, at the next stoppage of play, player strength is adjusted to 4 on 3 or 3 on 3, as appropriate" (84.3). So in overtime, live strength is a function of the penalties running **and** of whether a stoppage has occurred since the last expiry.
- Majors in overtime: same mapping, for five minutes, which is the rest of the period. Rule 19.4 (minor against major leaves a differential served as a major) applies "at any time in overtime".
- A PPG ends the game, so minor termination never matters in regular-season overtime.

### 10.2 Penalties carried from regulation into regular-season overtime (84.3, Table 15)

| Strength at the end of regulation | Overtime starts |
|---|---|
| 5v4 | **4v3** |
| 5v3 | **5v3**; when it becomes 5v4 or 5v5, adjusted at the next stoppage to 4v3 or 3v3 |
| 4v4 | **3v3**. The penalty times are removed from the penalty clock; players are released at the first whistle after expiry (Table 15 ex. 1) |
| 4v3 | 4v3 (Table 15 ex. 2, 3) |
| 3v3 | 3v3; can drift as high as 5v5 in continuous play, adjusted at the next stoppage (Table 15 ex. 5) |

Remaining time carries over unchanged. Penalized players stay on the penalty bench during the break before overtime (84.1). A penalty assessed at or after the final horn of a tied third period is served from the start of overtime.

### 10.3 Shootout (Rule 84.4)

- Regular season only, when overtime ends tied. Conducted under the penalty-shot rules (Rule 24).
- Home team chooses to shoot first or second. Teams alternate. **Three shots each**, ended early once the result is decided; then **sudden death**, one shot each per round.
- No player shoots twice until every eligible player on his team has shot.
- Ineligible: players serving a ten-minute misconduct, and players with a game misconduct or match penalty. Players whose minors or majors were unexpired at the end of overtime are not excluded by the text.
- The goalkeeper cannot be replaced once the shootout begins unless injured. From 2026-27 a replacement for an injured goalkeeper may take a brief warm-up.
- Every shootout goal is reviewed (37.3 (j)).
- **Final score:** the winner is credited with exactly **one** more goal than the score at the end of overtime, whatever the number of shootout goals. Shootout goals are not goals in the players' statistics.
- No clock runs. No penalty time runs. There is no strength.

### 10.4 Playoffs (Rule 84.5)

- No shootout. Full **twenty-minute** periods at **5-on-5**, sudden death, repeated until a goal. Fifteen-minute intermission before each, teams change ends.
- All regulation penalty rules apply unchanged: strength floor of three, 4v4 for coincidental minors, minors end on a goal (which also ends the game), penalties carry over from period to period.
- Coach's challenges are not available in overtime; the Situation Room initiates those reviews (38.3, 38.6).

### 10.5 Overtime goals are provisional

Every overtime goal is reviewed by the Situation Room, which also initiates the off-side, missed-stoppage and goalkeeper-interference reviews itself (38.3, 78.6). An overtime goal can be **overturned after the game appears to be over**, with the clock re-set for an off-side. **State consequence:** `FINAL` must not be terminal until the review window closes; the model needs a transition from "game over" back to live overtime.

## 11. Period and clock edge cases

### 11.1 Penalties across period boundaries

- Penalty time is playing time. It stops with every whistle and at the end of a period, and the unexpired remainder resumes when the next period starts. The rulebook has no single sentence stating this; it is assumed throughout: the penalty timekeeper must "ensure that penalized players return to the penalty box before the puck is dropped for the start of a new period" (35.1), a player may leave the penalty bench "at the end of each period" (70.4), and 84.3 and Table 15 carry third-period penalties into overtime. **[INFERENCE]** on that basis.
- A penalty expiring exactly at the end of a period: the team starts the next period at full strength.
- A misconduct or a coincidental penalty that expires during an intermission: the player is free at the start of the next period (the intermission is a stoppage).
- Penalties unexpired at the end of the game simply stop. In the regular season, unexpired minors and majors at the end of overtime have no effect on the shootout (10.3).

### 11.2 Penalties at the end of a period

- A delayed call still pending at the horn is assessed at the horn. It starts at 0:00 of the next period (or of overtime) with its full length.
- Penalties from a scrum after the horn are assessed "at the end (or start) of a period"; the next period begins with a centre-ice face-off (15.5 (ii)), and the penalties run from the opening face-off.
- A penalty shot awarded on a delayed whistle that outlasts the period is still taken (24.7).
- A penalty called in the final minute is recorded with the time rounded **up** to the whole second when tenths are displayed (35.6). Expect small disagreements with a feed that keeps tenths.
- A minor that cannot be served in full because regulation is ending may become a penalty shot for two specific infractions (63.6, 74.4).
- Rule 19.4 (last five minutes, minor against major) and Rule 46.12 (instigator in the last five minutes) change outcomes after 15:00 of the third period.
- Coach's challenges stop being available at 19:00 of the third period (38.6).
- A goal at the horn is reviewed for whether the puck crossed the line before time expired (37.3 (c)). Until that review ends, neither the score nor the end of the period is settled.

### 11.3 Clock corrections

| Cause | What happens | Rule |
|---|---|---|
| False face-off, face-off violation, puck out of play, where the clock ran | Lost time is **put back** on the game clock **and the penalty clocks** | 34.7, 37.6, 76.9, 85.7 |
| Clock failed to start | Officials stop play at a safe moment or at the next stoppage and re-set it | 34.7 |
| Goal found by video after play continued | Game and penalty clocks re-set to the time of the goal | 35.8, 37.2, 37.6 |
| Successful off-side or missed-stoppage challenge | Clock re-set to the time of the missed infraction | 38.7 |
| Any dispute about time | Decided by the Situation Room, final | 37.6 |
| Penalty clock malfunction | The game clock is used to work out expiry | 35.1 |

**State consequence:** the clock can move **backwards**, and when it does every running penalty's remaining time increases by the same amount. Store each penalty's start and scheduled end in game time (period plus elapsed) and derive "time remaining" from the current game clock; then a clock correction needs no per-penalty adjustment. Corrections that also void events (8.2, 8.3) must be handled as rollbacks, not as clock edits.

## 12. Edge cases that break naive state machines

Each scenario starts at 0-0, 5v5, with no penalties, in regulation, unless it says otherwise. Times are elapsed time in the period. "Reversible" lists what a review could still undo before the next face-off.

**1. Goal on a delayed minor: the penalty vanishes.**
5:00 arm up against A. H pulls its goalkeeper. 5:20 H scores.
State: H 1-0. 5v5. No penalty (15.2).
Reversible: goal (Situation Room; A's challenge). If A challenges off-side (missed at 5:10) and wins: 0-0, clock back to 5:10, and A's minor is **now assessed**, H on a 5v4 until 7:10 **[INFERENCE]**. If A challenges and loses: 1-0 stands, and A gets a 2:00 delay-of-game minor from 5:20, H on a 5v4 until 7:20 (38.8). Either way A is short-handed.

**2. Goal on a delayed double-minor: two minutes, not zero and not four.**
5:00 arm up against A (high stick, blood). 5:20 H scores.
State: H 1-0. A's player serves 2:00, 5:20 to 7:20, announced as a double-minor (15.3, 18.2). H 5v4. A second H goal before 7:20 ends it.
Reversible: goal; and the double-minor itself (60.3 review could rescind it, leaving no penalty).

**3. Goal on a delayed major: full five minutes.**
5:00 arm up against A (boarding). 5:20 H scores. Referee announces a major.
State: H 1-0. A short 5:20 to 10:20, H 5v4, does not end on further goals (15.2, 20.2).
Reversible: goal; the major (20.6: confirm, reduce, rescind). If reduced to a minor, whether the goal then washes it out is **[UNVERIFIED]**.

**4. Short-handed team takes a second penalty on a delayed call, and is scored on.**
3:00 A15 minor (H 5v4). 4:10 arm up against A23. 4:30 H scores.
State: H 1-0. A15 released (his minor had 0:30 left). A23's minor is **assessed in full**, 4:30 to 6:30. Still H 5v4 (15.4; Table 12 D2).
Naive error: washing out the signaled minor and returning to 5v5.

**5. Same, but the first penalty is a major.**
3:00 A15 major. 4:10 arm up against A23 for a minor. 4:30 H scores.
State: H 1-0. A23's minor is **washed out**. A15's major continues to 8:00. H 5v4 (15.4 second paragraph).

**6. Two minors signaled against one team in one delay, then a goal.**
5:00 arm up against A7. 5:08 A9 also fouls (arm stays up). 5:20 H scores.
State: H 1-0. One minor washed out, A's captain chooses which; the other is served 5:20 to 7:20. H 5v4 (15.2).
The caller needs to record which player sits.

**7. Power-play goals against a double-minor.**
3:00 A15 double-minor. Case (a): H scores at 4:30. Case (b): H scores at 5:30.
State (a): H 1-0. First minor ends; second runs 4:30 to 6:30. A15 stays in the box. Still 5v4 (Table 12 A1).
State (b): H 1-0. A15 released. 5v5 (Table 12 A2).

**8. Major plus minor to one player.**
3:00 A15 gets 5+2. H scores at 4:30 and again at 8:30.
State after 4:30: H 1-0, nothing ends, A15 has 5:30 of penalty time left. After 8:30: H 2-0, the trailing minor ends, A15 released, 5v5 (Table 12 B1, B2).

**9. Coincidental minors at 4v4, then a third penalty, then a goal.**
3:00 A15 and H12 minors (4v4). 3:30 A23 minor (H 4, A 3). 4:30 H scores.
State: H 1-0. **A23** is released, although A15 has less time left, because A15's penalty is coincidental (Table 12 G4). Strength 4v4 until 5:00, then 5v5.

**10. Same, but the third penalty is a major.**
3:00 A15 and H12 minors (4v4). 3:30 A23 major. 4:30 H scores.
State: H 1-0. **Nobody** is released (Table 12 G5). H 4, A 3 until 5:00; then H 5, A 4 until 8:30.

**11. One minor each while a penalty is already running: no 4v4.**
3:00 A15 minor (H 5v4). 3:30 A23 and H12 minors at the same stoppage.
State: still H 5v4. A23 and H12 sit for two minutes off the clock with substitutes on the ice, released at the first stoppage after 5:30. H scores at 4:30: A15 released, 5v5 (Table 12 G3).
Naive error: 4v3.

**12. Double-minors each: 5v5, not 4v4.**
6:00 A3 and H10 each get a double-minor for high-sticking at the same stoppage.
State: 5v5. Both sit four minutes off the clock (Table 13 ex. 3). One minor each would have been 4v4.

**13. Three penalties, no stoppage: the first player out is not the one whose penalty just ended.**
3:00 A15 minor. 3:30 A23 minor. 4:00 A6 minor (queued). Play runs without a whistle.
State by time: 5:00 A15's expires, A6's starts (to 7:00); A has 3 skaters; A15 **stays in the box**. 5:30 A23's expires; A is entitled to 4 skaters; **A15** comes out, A23 stays. 7:00 A6's expires; A is entitled to 5; **A23** comes out; A6 waits for a stoppage (26.1, 26.2).
Strength follows the count of running penalties only: 3 until 5:30, 4 until 7:00, then 5.

**14. Instigator.**
6:00 fight. A7 gets 2+5+10 (instigator), H9 gets 5.
State: majors cancel. A's minor is on the clock 6:00 to 8:00, served by an A substitute (20.1; Table 13 ex. 16). H 5v4. H scores at 7:00: the substitute is released, 5v5 (Table 12 G2). A7 himself remains for his major and misconduct; H9 is released at the first stoppage after 11:00.

**15. Minor plus misconduct, then a PPG.**
3:00 A7 gets 2+10. A substitute sits for the minor.
H scores at 3:40. State: H 1-0. Substitute released, 5v5. A7's misconduct starts at 3:40 instead of 5:00, and he is released at the first stoppage after 13:40 (22.3).

**16. High stick that goes 2, then 4, then 0.**
8:00 arm up against A for high-sticking. 8:05 whistle. Referee signals a minor. The H player is found to be cut: double-minor. Referees review (60.3): the cut came from a teammate's stick. Penalty rescinded.
State: no penalty, 5v5, clock at 8:05. The pending penalty passed through three lengths and was never served.

**17. Major reduced on review.**
8:00 whistle, A4 assessed a major for elbowing. Review (20.6) reduces it to a minor.
State: A4 serves 2:00, 8:00 to 10:00. It now **ends on a PPG**. Had it been confirmed: 5:00, no early end. Had it been rescinded: 5v5.

**18. PPG, then the short-handed team loses a challenge.**
3:00 A15 minor (H 5v4). 4:00 H scores; A15 released. A challenges for off-side.
Fails: H 1-0. A bench minor 4:00 to 6:00. H 5v4 again (38.8).
Succeeds (off-side at 3:50): 0-0. Clock back to 3:50. A15's minor restored with 1:10 left, expiring at 5:00. H 5v4 **[INFERENCE]** on the restoration.

**19. Second failed challenge in a game.**
A lost a challenge in the first period. In the second, at 10:00, H scores and A challenges goalkeeper interference; the call stands.
State: goal stands. A is assessed a **double-minor**, 10:00 to 14:00, behaving as two consecutive minors (38.8; scenario 7).

**20. Winning a challenge and going short-handed anyway.**
6:00 H enters the zone off-side, missed. 6:20 arm up against A (hook) with the puck still in the zone. 6:30 H scores; the minor is washed out. A challenges off-side and wins.
State: 0-0. Clock back to 6:00. A's hooking minor is served, recorded at 6:00, running 6:00 to 8:00. H 5v4 (38.7). If the hook had been a breakaway foul worth a penalty shot, it is assessed as a minor or major instead (38.7, new in 2026-27).

**21. Failed puck-over-glass challenge.**
8:00 A12 minor for delay of game, puck over the glass. A challenges that it was deflected; call stands.
State: A12's minor plus an additional minor to A, both from 8:00. H **5v3** until 10:00 **[INFERENCE]**. If A had already lost a challenge the added penalty is a double-minor: 5v3 to 10:00, then 5v4 to 12:00. If the challenge succeeds: no penalty at all (38.12).

**22. The goal nobody saw.**
10:00 H's shot crosses the line and comes out; play continues. 10:15 arm up against H. 10:25 A scores. Review of the 10:00 play.
(a) H's goal is good: H 1-0. **A's goal does not count.** Clock back to 10:00. H's minor is assessed (penalties in the interval stand) and runs from 10:00. A 5v4 (37.2). Had the arm been up against A instead, that minor would be nullified by H's goal.
(b) H's puck was kicked in: no goal for H, **no goal for A either**, clock back to 10:00, H's minor assessed.
(c) H's puck never crossed: A 1-0, no clock change, H's signaled minor washed out by A's goal.

**23. Own goal on a delayed call.**
7:00 arm up against A. H pulls its goalkeeper. 7:10 an H back-pass rolls into H's empty net.
State: **A 1-0** (78.5 (xi)). A's penalty is still assessed, 7:10 to 9:10, H 5v4 **[INFERENCE]**. In regular-season overtime: game over, A wins (84.2).

**24. "Goal" by the offending team on a delayed call.**
7:00 arm up against A. 7:06 the puck deflects in off an A player without A having gained control.
State: no goal. Whistle. A's penalty assessed from 7:06 (78.5 (xi)).

**25. Penalty shot while a penalty is running.**
3:00 A15 minor (H 5v4). 3:40 A20 hauls down an H player on a breakaway; penalty shot.
Shot scores: H 1-0. **A15 is not released** and still has 1:20 (16.2). No penalty to A20 (24.6). Clock still 3:40. H 5v4 until 5:00.
Shot misses: same, without the goal.
If the foul had been an injury high-stick: A20 serves 2:00 either way, making it 5v3 (24.6, 60.5).

**26. Penalty-shot foul, but the fouled team scores first.**
3:00 A15 minor. 3:40 A20 fouls an H player on a breakaway; arm up. 3:44 H scores on the same play.
State: H 1-0. No penalty shot. A20's foul is assessed as a minor, 3:44 to 5:44, and A15 is released (15.4 third paragraph). H 5v4.
At 5v5 instead: goal, and A20's minor is washed out **[INFERENCE]**.

**27. Awarded goal into an empty net.**
19:20 of the third, H leads 2-1, A has pulled its goalkeeper. An H player with a clear path to the empty net is tripped from behind in the neutral zone.
State: H 3-1 immediately, no shot (57.4). No penalty shot. A's tripping minor is not served **[INFERENCE]**. If A had been short-handed by a minor, that minor would end (16.2).

**28. Empty-net goal against a short-handed team.**
18:30 A15 minor. A, trailing, pulls its goalkeeper (5 skaters each, A without a goalkeeper). 19:10 H scores into the empty net.
State: H +1. A15 released **[INFERENCE]** (A was below H's numerical strength). 5v5, A's goalkeeper presumably back in or out again by choice.

**29. Regular-season overtime: a penalty adds a skater.**
OT 1:00 A minor. OT 1:30 second A minor. No whistle until 3:20.
State: 1:00 H 4, A 3. 1:30 H 5, A 3. 3:00 first penalty expires, the player steps out: H 5, A 4. 3:20 whistle: adjusted to H 4, A 3. 3:30 second expires in play: H 4, A 4. Next whistle: 3v3 (84.3).

**30. Regular-season overtime: Table 16.**
OT 0:30 A23 minor (A 3, H 4). 1:00 H17 minor (3v3). 1:30 A7 minor (A 3, H 4).
With no whistle: 2:30 A23 out (4v4). 3:00 H17 out (A 4, H 5). 3:30 A7 out (5v5). At whichever stoppage comes next, strength is re-set to what the still-running penalties dictate: 3v3 if none or one each, 4v3 if one side has one more (Table 16).

**31. Penalty carried into overtime.**
Third period, tied. 19:20 A minor. Regulation ends with 1:20 left on it (H 5v4).
State: overtime starts **H 4, A 3** with 1:20 remaining (84.3). OT 1:20 it expires: 4v4 until the next whistle, then 3v3.
With 4v4 at the end of regulation instead (one minor each at 19:10): overtime starts 3v3, both players in the box and off the clock, released at the first whistle after OT 1:10 (Table 15 ex. 1).

**32. Delayed call at the horn.**
Third period, tied, 19:57 arm up against A. Horn at 20:00 with H still in possession.
State: A's minor assessed at 20:00, served from OT 0:00 to 2:00. Overtime starts H 4, A 3. In the first or second period the same thing gives H a full two-minute 5v4 from the start of the next period.

**33. Last five minutes: minor against major.**
Third period 16:00, same stoppage: A3 minor, H5 major.
State: only the three-minute difference goes on the clock. **H** is short 16:00 to 19:00, A 5v4, and it is served as a major: it does not end if A scores (19.4; Table 13 ex. 19).
The same pair at 10:00 of the second period: both on the clock, 4v4 until 12:00, then A 5v4 until 15:00 (Table 12 G6).

**34. The overtime winner that was not.**
Regular-season OT 2:10, H scores. The Situation Room initiates an off-side review (38.3): H was off-side at 2:02.
State: goal removed, game **not** over, clock back to 2:02 (2:58 left), 3v3. Had the call stood: final, H wins by one.

**35. Goal by a team with a player illegally on the ice.**
3:00 A15 minor. At 4:40 the timekeeper lets him out 20 seconds early. 4:50 A scores.
State: no goal (68.5, 70.9). A15 returns to serve his unexpired 0:20, counted from when he left; no extra penalty because the error was the timekeeper's. Had he left on his own: an additional minor (70.4).

**36. Goal disallowed on a linesperson's report.**
9:00 A scores. A linesperson reports that an A player cut an H player with a high stick just before the goal, unseen by the referees.
State: no goal. A double-minor from 9:00. H 5v4 (32.4, 78.5 (viii)).

**37. Goalkeeper's minor.**
12:00 A's goalkeeper is penalized for playing the puck in the restricted area.
State: H 5v4 for two minutes. The goalkeeper stays in net. A skater who was on the ice at 12:00 sits (27.1, 27.8). A feed may attribute the penalty to the goalkeeper and "served by" to the skater.

**38. Ejected player's major with nobody in the box.**
5:00 A4 major plus game misconduct. A forgets to put a substitute in the box. The major expires at 10:00 during play.
State: A keeps playing with four skaters until the next whistle, but is "not officially considered short-handed" (20.3). If H scores at 10:20 it is not a PPG for rule purposes and nothing ends.

## 13. Design implications (not rulebook text)

These are engineering conclusions drawn from the rules above, offered as input to the redesign.

1. **Penalty as an object with a lifecycle.** Fields that the rules require to be mutable: team, type, segments (a double-minor is two; 5+2 is a major then a minor), status (`signaled`, `announced`, `under_review`, `running`, `queued`, `ended`, `washed_out`, `rescinded`), on-clock or off-clock, coincidental-pair flag, start time, scheduled end, end reason (`expired`, `goal`, `period_end`, `rescinded`).
2. **Pending penalties are a list per team**, each of unknown type until announced. A boolean cannot represent scenarios 4, 6 or 20.
3. **Goals are objects with a status** (`called`, `under_review`, `confirmed`, `overturned`) and a record of their side effects (penalty ended, penalty washed out, queued penalty started, game ended) so that an overturn can reverse exactly those.
4. **Reviews are objects attached to one goal, one no-goal or one penalty**, with a type and an outcome. Several can be open at one stoppage.
5. **The face-off is the commit point.** Everything since the last whistle is provisional until play resumes.
6. **Strength is derived, not stored**: from the running penalties, the period type, and, in regular-season overtime, whether a stoppage has occurred since the last expiry.
7. **Store penalty times in game time** so a clock correction does not need per-penalty edits.
8. **Inputs the caller cannot derive** and must either enter or take from the feed: the type of a signaled penalty; the captain's choice in uneven coincidental penalties; which minor is washed out when two were signaled; the re-set clock time after a successful challenge; the number of failed challenges per team.
9. **Reconciling with a data feed.** Expect systematic, legitimate differences: coincidental penalties appear in a feed's penalty list but not on any clock; a goal-shortened double-minor is labelled 4 minutes and lasts 2; penalties after a successful off-side challenge are time-stamped at the off-side, earlier than the caller saw them; final-minute penalty times are rounded up; goalkeeper and bench penalties show a different "served by"; a misconduct start time shifts when the minor ahead of it ends on a goal; overturned goals may appear and then be deleted rather than marked. A feed normally lags the caller for signaled penalties and leads it for exact times.

## 14. Recent rule changes

Verified by comparing the 2025-26 and 2026-27 rulebook texts:

| Rule | Change in 2026-27 | State relevance |
|---|---|---|
| 38.7 | New sentence: if a penalty assessed between a missed off-side or missed stoppage and the successful challenge "would have resulted in a penalty shot for the attacking team, that penalty will be assessed as a minor or major penalty (as appropriate)". Wording also changed from "the video review that disallows" to "a successful challenge that disallows" | A penalty shot can be converted to a time penalty by a later review (scenario 20) |
| 83.1 | Off-side: a puck carrier crossing ahead of the puck is on-side if he had possession and control before the **trailing skate** fully crossed the blue line (previously "both skates") and keeps control immediately after | Affects off-side challenge outcomes only |
| 79.1 | Hand pass: an inadvertent deflection off a hand is no violation (the "no advantage gained" condition was removed) | Affects missed-stoppage challenges only |
| 84.4 | A replacement for a goalkeeper removed for medical evaluation or injury in the shootout may have a brief warm-up | None |
| 9.8 | Mandatory neck protection for players with no NHL experience | None |

Rules 15 to 27 (all penalty mechanics), Rule 37, the rest of Rule 38, Rule 78 and Reference Tables 12 and 13 are textually unchanged between the two editions apart from heading wording.

Earlier changes that shaped the current text. **[UNVERIFIED]**: these dates are from memory and were not checked against older rulebooks.

- Regular-season overtime at 3-on-3: 2015-16. Coach's challenge introduced: 2015-16.
- Failed challenges penalized with a minor, then a double-minor, with the time-out requirement dropped; challenge extended to missed stoppages; referee review of majors, match penalties and high-sticking double-minors: 2019-20.
- Coach's challenge for the puck-over-glass delay-of-game minor (38.2 (d)): 2024-25.

## 15. Items not verified against the rulebook text

**Inferences** (follow from cited rules, not stated literally)

1. The "control of the puck" definition in 57.3 is the one applied to the delayed call in 15.1 (4.1).
2. A sixth attacker for a pulled goalkeeper does not make the opponent short-handed; numerical strength counts the goalkeeper (4.2, 9.3).
3. A signaled double-minor against a team short-handed only by a major is cut to 2:00 by a goal (4.2).
4. On an own goal during a delayed call, the signaled penalty is still assessed (4.3, scenario 23).
5. When a penalty-shot foul is followed by a goal on the same play at even strength, the minor is washed out (7.1, scenario 26).
6. The minor for a foul that produces an awarded goal is not served (7.6, scenario 27).
7. An empty-net goal against a short-handed team that has pulled its goalkeeper ends its minor (9.3, scenario 28).
8. When a goal is overturned: penalty clocks are re-set with the game clock under 38.7; a minor ended by the goal is restored; a signaled minor washed out by the goal is assessed; a shortened double-minor reverts to four minutes; a queued penalty reverts to queued (8.3; scenarios 1, 18, 20).
9. A failed puck-over-glass challenge produces a two-skater disadvantage (8.3, scenario 21).
10. The general strength formula for regular-season overtime (10.1).
11. Unexpired penalty time carries from one regulation period to the next; no single clause says so (11.1).

**Unverified** (practice, history, or a gap in the rules)

12. Whether a high-sticking minor can be upgraded to a double-minor after play has resumed (section 6, row 2).
13. Which minor is washed out when a minor and a double-minor are both signaled and a goal is scored (4.2).
14. Whether a major reduced to a minor on review is then washed out by a goal that was scored during its delayed call (8.4, scenario 3).
15. Whether a minor for goalkeeper interference is cancelled when the NO GOAL call it accompanied is overturned on a challenge under 38.2 (c)(ii). The rulebook only says the goal is allowed.
16. Whether the high-sticking double-minor review can leave a single minor in place; the text offers only confirm or rescind (8.4).
17. Whether the failed-challenge penalty is formally a "bench minor"; 38.8 says "minor penalty" assessed to the team (8.3).
18. Whether other rule codes allow declining a penalty shot; only the NHL rulebook was checked, and it has no such option (7.4).
19. The seasons in which earlier rule changes were introduced (section 14).
20. Exact release times of players serving stacked off-clock penalties after a goal shortens the penalty ahead of them (scenario 14); derived from 22.3 and Table 12 G15, not shown for that case.

## 16. Sources

- National Hockey League Official Rules 2026-2027: https://media.nhl.com/site/asset/public/ext/2026-27/2026-27Rules.pdf (primary source; Rules 8, 15 to 27, 29, 32, 34, 35, 37, 38, 41 to 64, 67 to 72, 74, 77, 78, 84, 86 and Reference Tables 3 to 5, 9 to 16).
- National Hockey League Official Rules 2025-2026: https://media.nhl.com/site/asset/public/ext/2025-26/2025-26Rules.pdf (used only for the comparison in section 14).
