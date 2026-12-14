#!/usr/bin/env python3
"""Enumerate coarse state classes of the caller app and the NHL model, and chains of caller events.

Usage (standard library only, Python 3.9+):

    python3 scripts/state_map/enumerate_states.py            # writes the generated files beside this script
    python3 scripts/state_map/enumerate_states.py --full     # also writes every surviving pair (large CSV)

Writes, in this directory:

    permutations_summary.md    counts: raw product, pruned, classification, flags, chain results
    permutation_signatures.csv every distinct (classification, flags) signature with its count and one example
    dimension_pairs.csv        the per-dimension verdict tables the pair classification is built from
    chains.csv                 every chain of 2-5 caller events x model lag whose selected row is wrong or missing
    permutations_full.csv      (--full only) every surviving caller-state x model-state pair

Part 1 (pairs) is a product of coarse classes, described in docs/state-map.md sections 1, 2 and 5.
Part 2 (chains) replays caller events through the next-play rules. Those rules are transcribed from
qlt_nhl/versions/engine/next_play.py (_after_goal, _after_penalty, _kind) in the QLT repository; if that file
changes, change AFTER_GOAL / AFTER_PENALTY here to match.

Assumed model change (not yet in the code): the model state never has a goalie pulled; a pull exists only as a
next-play row.

Penalty records (caller, 14 Dec 2026): each record has an arm (`delayed`: up from `penalty_called` until ARM DOWN,
or until PUCK DEAD once it has a length, or until its length is set after a PUCK DEAD) and an optional length. The
caller classes below split "open" by the arm. The chains count the feed's waiting delayed call (penalty_box rule 9:
the model shows the other team on a 2:00 minor while the call waits), which is what makes a length's row double count
(docs/state-map.md 6.3), and compare a naive selector with one that knows whether the model already holds the call.
"""
import csv
import itertools
import os
import sys
from collections import Counter

HERE = os.path.dirname(os.path.abspath(__file__))
OTHER = {"home": "away", "away": "home"}

# ------------------------------------------------------------------ part 1: caller classes

C_PHASE = ["REG", "OT", "SO"]
C_PUCK = ["live", "dead"]
# Penalty records the caller holds ON a team that are not known to be over (the caller has no clock, FR2.3).
#   up                  one record, arm up (delayed call running), length unknown
#   up_minor/double/major  one record, arm up, length already set ("UP · 2")
#   open                one record, arm down, length unknown ("? MIN")
#   minor/double/major  one record, arm down, length set
#   nonstrength         misconduct, game misconduct (no strength effect)
#   two                 two strength records, arms down
#   two_up              two records, arms up, lengths unknown (two players on one delayed call)
#   short_plus_up       a strength record arm down (being served) and a new one arm up, length unknown
C_PEN = ["none", "up", "up_minor", "up_double", "up_major", "open", "minor", "double", "major", "nonstrength", "two",
         "two_up", "short_plus_up"]
ARM_UP = {"up", "up_minor", "up_double", "up_major", "two_up", "short_plus_up"}
LENGTH_UNKNOWN = {"up", "open", "two_up", "short_plus_up"}
STRENGTH = set(C_PEN) - {"none", "nonstrength"}
KIND = {"up_minor": "minor", "up_double": "double", "up_major": "major", "minor": "minor", "double": "double",
        "major": "major"}
RANK = {"minor": 0, "double": 1, "major": 2}
C_REVIEW = ["none", "goal", "penalty", "notarget"]
C_SHOT = ["none", "active"]            # penalty shot awarded or in progress
C_GOALIE = ["none", "home", "away"]    # the team whose goalie the caller has marked pulled

# ------------------------------------------------------------------ part 1: model classes

M_PHASE = ["REG_LIVE", "REG_PULLWIN", "REG_INT", "OT", "SO", "FINAL"]   # REG_PULLWIN: P3, 6:00 or less left
M_PP = ["even"] + [f"{team}_{kind}" for team in ("home", "away") for kind in ("minor", "double", "major", "two_man")]
# Score, relative to the caller's: who has one more goal than the other system, and for which team.
M_SCORE = ["equal", "caller_ahead_home", "caller_ahead_away", "model_ahead_home", "model_ahead_away"]

ROWS_PHASES = ("REG_LIVE", "REG_PULLWIN", "REG_INT")   # next_play.in_regulation


def caller_prune(phase, puck, pen_home, pen_away, review, shot, goalie):
    """The rule that makes this caller class impossible, or None. `app_only` rules are states the hockey rules
    forbid but the app (as specified) can still be tapped into; they are counted separately."""
    pens = (pen_home, pen_away)
    if phase == "SO":
        if pen_home != "none" or pen_away != "none":
            return "C1 no time penalties in a shootout (Rule 84.4)"
        if shot != "none" or goalie != "none" or puck != "dead":
            return "C2 shootout board has no puck, pull or penalty-shot state (app design)"
        if review in ("penalty", "notarget"):
            return "C3 a shootout review can only concern a shootout attempt"
    if review != "none" and puck == "live":
        return "C4 reviews happen at a stoppage (Rules 37, 38)"
    if shot == "active" and puck == "live":
        return "C5 a penalty shot is taken with the clock stopped (Rule 24.2)"
    if shot == "active" and review != "none":
        return "C6 a review and a penalty shot do not overlap [inference]"
    if review == "penalty" and pen_home == "none" and pen_away == "none":
        return "C7 a penalty review needs a penalty record to attach to (FR5.1)"
    if pen_home in ARM_UP and pen_away in ARM_UP and puck == "live":
        return "C8 app_only: a second infraction by the team in control stops play (Rule 15.1)"
    if puck == "dead" and any(p in ("up_minor", "up_double", "up_major") for p in pens):
        return ("C9 app_only: the whistle ends a delayed call (Rule 15.1); PUCK DEAD takes down every arm with a length, "
                "so one stays up only for a call tapped with the puck already dead")
    return None


def model_prune(phase, pp, score):
    if phase in ("SO", "FINAL") and pp != "even":
        return "M1 no power play in a shootout or at final (penalty_box rule 1; state.py derive)"
    return None


def classify(c, m):
    """Verdicts for one caller class x model class pair: a list of (dimension, verdict, note)."""
    phase, puck, pen_home, pen_away, review, shot, goalie = c
    m_phase, m_pp, m_score = m
    out = []
    rows = m_phase in ROWS_PHASES

    # --- period
    if m_phase == "FINAL":
        out.append(("period", "unmappable", "caller has no FINAL state"))
    elif phase == "REG":
        if m_phase in ("OT", "SO"):
            out.append(("period", "conflict", "model is a period ahead of the caller"))
        elif m_phase == "REG_INT" and puck == "live":
            out.append(("period", "transient", "model still at intermission; no period-start event"))
    elif phase == "OT":
        if m_phase in ROWS_PHASES:
            out.append(("period", "transient", "caller in OT, feed still in regulation"))
        elif m_phase == "SO":
            out.append(("period", "conflict", "model is a period ahead of the caller"))
    elif phase == "SO":
        if m_phase == "OT":
            out.append(("period", "transient", "caller in shootout, feed still in OT"))
        elif m_phase in ROWS_PHASES:
            out.append(("period", "conflict", "caller two periods ahead of the feed"))

    # --- score
    if m_score.startswith("caller_ahead"):
        if m_phase in ("OT", "SO"):
            out.append(("score", "unmappable", "model holds the score level until final; no goal row outside regulation"))
        elif m_phase == "FINAL":
            out.append(("score", "conflict", "final score differs from the caller's"))
        else:
            out.append(("score", "transient", "goal not yet on the feed (median 29 s)"))
    elif m_score.startswith("model_ahead"):
        if review == "goal":
            out.append(("score", "transient", "caller removed a goal on review; feed keeps it a median 143 s"))
        else:
            out.append(("score", "conflict", "feed has a goal the caller does not (phantom goal or missed tap)"))

    # --- penalties
    m_team, m_kind = (None, None) if m_pp == "even" else m_pp.split("_", 1)
    pens = {"home": pen_home, "away": pen_away}
    strength = {t: p for t, p in pens.items() if p in STRENGTH}
    if phase == "SO":
        pass
    elif not strength:
        if m_team is not None:
            ns = pens[OTHER[m_team]] == "nonstrength"
            if ns and m_kind == "minor":
                out.append(("penalty", "transient", "feed placeholder '2 minutes for Misconduct' priced as a minor until retyped"))
            else:
                out.append(("penalty", "conflict", "model has a power play the caller has no penalty for"))
    elif len(strength) == 2:
        same = pen_home == pen_away and pen_home in ("minor", "double", "major")
        if not rows:
            out.append(("penalty", "unmappable", "no rows outside regulation"))
        else:
            out.append(("penalty", "unmappable", "penalties on both teams need two chained rows; 4-on-4 not on the wire"))
        if same and m_team is not None:
            out.append(("penalty", "transient", "coincidental pair arriving one message at a time (median 10 s)"))
        elif not same and m_team is None and all(p in KIND for p in strength.values()):
            out.append(("penalty", "transient", "unequal pair: model shows even until one message or expiry"))
    else:
        (on, cls), = strength.items()
        gainer = OTHER[on]
        kind = KIND.get(cls)
        if not rows:
            out.append(("penalty", "unmappable", "no rows outside regulation"))
        elif cls in ("up", "open"):
            out.append(("penalty", "unmappable", "length unknown: no row for an open penalty"))
        elif cls == "two_up":
            out.append(("penalty", "unmappable", "two delayed calls on one team, lengths unknown: no row"))
        elif cls == "short_plus_up":
            out.append(("penalty", "unmappable", "second penalty on a team already short, length unknown: no row"))
        elif cls == "two" and m_team != gainer:
            out.append(("penalty", "unmappable", "second penalty needs a row from a state the model has not reached"))
        if m_team is None:
            if cls in ARM_UP:
                note = "delayed call not yet on the feed"
            else:
                note = "penalty not yet on the feed (median 30 s)"
                if cls != "open":
                    note += ", or it has expired: the caller has no clock to tell"
            out.append(("penalty", "transient", note))
        elif m_team == on:
            out.append(("penalty", "conflict", "model gives the power play to the penalised team (wrong team on one side)"))
        elif cls in ("up", "open"):
            pass  # the model's waiting call or penalty already shows the power play: consistent
        elif cls in ("two", "two_up", "short_plus_up"):
            if m_kind != "two_man":
                note = {"two": "one of two penalties on the feed, or one has expired (no caller clock)",
                        "two_up": "the feed's waiting call prices one minor for two delayed calls",
                        "short_plus_up": "only the penalty already served is on the feed"}[cls]
                out.append(("penalty", "transient", note))
        elif m_kind == "two_man":
            out.append(("penalty", "conflict", "model has two penalties on the team, caller one"))
        else:
            if m_kind != kind:
                if cls in ARM_UP and m_kind == "minor":
                    out.append(("penalty", "transient", "model prices the waiting delayed call as a 2:00 minor until the real penalty posts (rule 9)"))
                elif m_kind == "minor":
                    out.append(("penalty", "transient", "feed placeholder minor not yet retyped (median 21 s), or a double in its second half"))
                elif RANK[m_kind] > RANK[kind]:
                    out.append(("penalty", "conflict", "model has a longer penalty than the caller assigned"))
                else:
                    out.append(("penalty", "conflict", "model has a shorter penalty than the caller assigned (not a placeholder)"))
            # The model already shows this penalty (or its waiting call): a row for the length, applied on top, counts
            # it twice (6.3). A flag only: it does not change the pair's class.
            if cls in ARM_UP:
                out.append(("selection", "hazard", "model already shows the delayed call: the length's row on top would double count (6.3)"))
            else:
                out.append(("selection", "hazard", "model already shows the penalty: a row still applied on top double counts (handover, 6.1)"))

    # --- caller-only states
    if review != "none":
        out.append(("review", "unmappable", "no review state in the model and no row"))
    if shot != "none":
        out.append(("penalty_shot", "unmappable", "no penalty-shot state in the model and no row"))
    if goalie != "none":
        delayed = pens[OTHER[goalie]] in ARM_UP and puck == "live"
        if delayed:
            out.append(("goalie", "unmappable", "extra attacker on a delayed call: must not select the pull row"))
        elif m_phase == "REG_PULLWIN":
            out.append(("goalie", "transient", "pull row exists only if that team is down 1 or 2; model state never shows it"))
        else:
            out.append(("goalie", "unmappable", "no pull row outside P3 last 6:00; model state never pulled"))
    return out


ORDER = ["conflict", "unmappable", "transient", "consistent"]


def overall(verdicts):
    """The pair's class. `hazard` flags (selection risks) are counted but do not change it."""
    kinds = {v for _, v, _ in verdicts if v != "hazard"}
    return next(k for k in ORDER if k in kinds) if kinds else "consistent"


# ------------------------------------------------------------------ notifications (nhl_pss docs/conflicts.md)
# What nhl_pss does about each verdict under the owner's rules of 14 Dec: a SportsRadar update the caller does not
# have is a conflict at once (a prompt to the caller, the price flagged); a caller event SportsRadar does not have yet
# is "awaiting SportsRadar"; a length SportsRadar has not typed is waited for; the rest raise nothing (periods,
# reviews, penalty shots and pulls are not compared; unmappable rows are the selector's business).
NOTICE = {
    "feed has a goal the caller does not (phantom goal or missed tap)": "G1",
    "final score differs from the caller's": "G4",
    "goal not yet on the feed (median 29 s)": "A1",
    "model holds the score level until final; no goal row outside regulation": "A1",
    "caller removed a goal on review; feed keeps it a median 143 s": "A3",
    "model has a power play the caller has no penalty for": "P1",
    "model has two penalties on the team, caller one": "P1",
    "model gives the power play to the penalised team (wrong team on one side)": "P2",
    "model has a longer penalty than the caller assigned": "P3",
    "model has a shorter penalty than the caller assigned (not a placeholder)": "P3",
    "feed placeholder minor not yet retyped (median 21 s), or a double in its second half": "W1",
    "feed placeholder '2 minutes for Misconduct' priced as a minor until retyped": "W1",
    "model prices the waiting delayed call as a 2:00 minor until the real penalty posts (rule 9)": "W1",
}
NOTICE_PREFIX = {"penalty:transient": "A2"}        # every other penalty transient: the caller's penalty is not on the feed yet
NOTICE_ORDER = ["G1", "G2", "G3", "G4", "P1", "P2", "P3", "P4", "P5", "P6", "A1", "A2", "A3", "A4", "W1"]


def notices(c, m, verdicts):
    """The notification codes one pair raises (a set; empty = nothing to say)."""
    out = set()
    for d, v, n in verdicts:
        code = NOTICE.get(n) or NOTICE_PREFIX.get(f"{d}:{v}")
        if code:
            out.add(code)
    # P4: the caller has not set a length; the feed's power play is the one that penalty gives. nhl_pss offers the
    # feed's length once SportsRadar has typed it (a placeholder or a waiting call is no length).
    pens = {"home": c[2], "away": c[3]}
    strength = {t: cls for t, cls in pens.items() if cls in STRENGTH}
    m_team = None if m[1] == "even" else m[1].split("_", 1)[0]
    if c[0] != "SO" and len(strength) == 1:
        (on, cls), = strength.items()
        if cls in ("up", "open") and m_team == OTHER[on]:
            out.add("P4")
    return out


def run_pairs(full):
    callers, c_pruned, app_only = [], Counter(), 0
    for c in itertools.product(C_PHASE, C_PUCK, C_PEN, C_PEN, C_REVIEW, C_SHOT, C_GOALIE):
        why = caller_prune(*c)
        if why and "app_only" in why:
            app_only += 1
        if why:
            c_pruned[why] += 1
        else:
            callers.append(c)
    models, m_pruned = [], Counter()
    for m in itertools.product(M_PHASE, M_PP, M_SCORE):
        why = model_prune(*m)
        if why:
            m_pruned[why] += 1
        else:
            models.append(m)

    c_raw = len(C_PHASE) * len(C_PUCK) * len(C_PEN) ** 2 * len(C_REVIEW) * len(C_SHOT) * len(C_GOALIE)
    m_raw = len(M_PHASE) * len(M_PP) * len(M_SCORE)
    by_class, by_flag, signatures = Counter(), Counter(), {}
    by_notice, by_headline = Counter(), Counter()
    writer = handle = None
    if full:
        handle = open(os.path.join(HERE, "permutations_full.csv"), "w", newline="")
        writer = csv.writer(handle)
        writer.writerow(["c_phase", "c_puck", "c_pen_on_home", "c_pen_on_away", "c_review", "c_penalty_shot",
                         "c_goalie_pulled", "m_phase", "m_power_play", "m_score_vs_caller", "class", "verdicts"])
    for c in callers:
        for m in models:
            verdicts = classify(c, m)
            cls = overall(verdicts)
            by_class[cls] += 1
            codes = notices(c, m, verdicts)
            for code in codes:
                by_notice[code] += 1
            conflicts = sorted(code for code in codes if code[0] in "GP")
            by_headline["conflict: " + " + ".join(conflicts) if conflicts else
                        "awaiting SportsRadar" if any(code[0] == "A" for code in codes) else
                        "waiting for a typed length" if "W1" in codes else "nothing to say"] += 1
            flags = tuple(sorted({f"{d}:{v}:{n}" for d, v, n in verdicts}))
            for flag in flags:
                by_flag[flag] += 1
            entry = signatures.setdefault((cls, flags), [0, c + m])
            entry[0] += 1
            if writer:
                writer.writerow(list(c) + list(m) + [cls, " | ".join(flags)])
    if handle:
        handle.close()

    with open(os.path.join(HERE, "permutation_signatures.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["class", "count", "verdicts", "example_caller(phase,puck,pen_on_home,pen_on_away,review,shot,goalie)",
                    "example_model(phase,power_play,score)"])
        for (cls, flags), (count, ex) in sorted(signatures.items(), key=lambda kv: (ORDER.index(kv[0][0]), -kv[1][0])):
            w.writerow([cls, count, " | ".join(flags), "/".join(ex[:7]), "/".join(ex[7:])])

    # The per-dimension tables: each dimension varied alone against the model, everything else at rest.
    rest = {"phase": "REG", "puck": "dead", "pen_home": "none", "pen_away": "none", "review": "none",
            "shot": "none", "goalie": "none"}
    with open(os.path.join(HERE, "dimension_pairs.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["caller_dimension", "caller_value", "m_phase", "m_power_play", "m_score_vs_caller", "class", "verdicts"])
        dims = [("phase", C_PHASE), ("pen_home", C_PEN), ("review", C_REVIEW), ("shot", C_SHOT), ("goalie", C_GOALIE)]
        for name, values in dims:
            for value in values:
                s = dict(rest, **{name: value})
                if name == "review" and value == "penalty":
                    s["pen_home"] = "minor"
                c = (s["phase"], s["puck"], s["pen_home"], s["pen_away"], s["review"], s["shot"], s["goalie"])
                if caller_prune(*c):
                    continue
                for m in models:
                    verdicts = classify(c, m)
                    w.writerow([name, value, *m, overall(verdicts),
                                " | ".join(f"{d}:{v}:{n}" for d, v, n in verdicts)])

    return {"c_raw": c_raw, "m_raw": m_raw, "callers": len(callers), "models": len(models), "c_pruned": c_pruned,
            "m_pruned": m_pruned, "app_only": app_only, "by_class": by_class, "by_flag": by_flag,
            "signatures": len(signatures), "by_notice": by_notice, "by_headline": by_headline}


# ------------------------------------------------------------------ part 2: chains
# The power play as the model's wire carries it: (team with the advantage, seconds, kind, two-man seconds).
EVEN = (None, 0, "minor", 0)
HALF = 120
SECONDS = {"minor": 120, "double": 240, "major": 300}


def kind_of(serving):
    ends = [(left, kind) for left, kind in serving if kind != "major"]
    if not ends:
        return "major"
    left, kind = min(ends, key=lambda x: x[0])
    return "double" if kind == "double" and left > HALF else "minor"


def after_goal(pp, scorer):                       # next_play._after_goal
    team, seconds, kind, two = pp
    if team is None or scorer != team or kind == "major":
        return pp
    if two > 0:
        return (team, seconds, "minor", 0)
    if kind == "double" and seconds > HALF:
        return (team, HALF, "minor", 0)
    return EVEN


def after_penalty(pp, on, kind):                  # next_play._after_penalty
    seconds = SECONDS[kind]
    team, left, now_kind, two = pp
    gainer = OTHER[on]
    if team is None:
        return (gainer, seconds, kind, 0)
    if team == on:
        if two > 0:
            if seconds <= two:
                return (team, left, now_kind, two - seconds)
            return (team, two, now_kind, 0)
        return EVEN
    if two > 0:
        end = two + seconds
        return (team, max(left, end), now_kind, min(left, end))
    return (team, max(left, seconds), kind_of([(left, now_kind), (seconds, kind)]), min(left, seconds))


# A model state for the chain replay: (home score, away score, power play, home pulled, away pulled).
STARTS = {
    "even 0-0": ((0, 0, EVEN, False, False), False),
    "home PP minor 1:20": ((0, 0, ("home", 80, "minor", 0), False, False), False),
    "home PP double 3:20": ((0, 0, ("home", 200, "double", 0), False, False), False),
    "P3 5:00 left, home down 1": ((1, 2, EVEN, False, False), True),
}

# Caller events. "call" opens a penalty record with no length; "len*" gives the oldest open record on that team a
# length; "wash" closes it as no penalty; "overturn" removes the newest standing goal (FR5.2).
EVENTS = (["goal_home", "goal_away", "call_home", "call_away", "overturn", "pull_home", "back_home"]
          + [f"{a}_{t}" for t in ("home", "away") for a in ("len2", "len4", "len5", "wash")])
LEN_KIND = {"len2": "minor", "len4": "double", "len5": "major"}


def valid(history, event, pull_window):
    """May the caller send `event` after `history` (a tuple of events)?"""
    open_ = {"home": 0, "away": 0}
    goals, pulled = 0, False
    for e in history:
        a, _, t = e.partition("_")
        if a == "call":
            open_[t] += 1
        elif a in LEN_KIND or a == "wash":
            open_[t] -= 1
        elif a == "goal":
            goals += 1
        elif a == "overturn":
            goals -= 1
        elif a == "pull":
            pulled = True
        elif a == "back":
            pulled = False
    a, _, t = event.partition("_")
    if a in LEN_KIND or a == "wash":
        return open_[t] > 0
    if event == "overturn":
        return goals > 0 and history and history[-1].startswith("goal")   # the review follows its goal
    if event == "pull_home":
        return pull_window and not pulled
    if event == "back_home":
        return pulled
    return True


def standing(history):
    """The events still in force: an overturn removes the newest goal."""
    out = []
    for e in history:
        if e == "overturn":
            for i in range(len(out) - 1, -1, -1):
                if out[i].startswith("goal"):
                    del out[i]
                    break
        else:
            out.append(e)
    return out


def truth(start, history):
    """The model state the feed should arrive at: the standing events replayed through the next-play rules, plus
    a 2:00 minor for each waiting delayed call (rule 9). The clock does not move (spec D2). A pull IS in the true
    state."""
    home, away, pp, hp, ap = start
    for e in standing(history):
        a, _, t = e.partition("_")
        if a == "goal":
            home, away = home + (t == "home"), away + (t == "away")
            pp = after_goal(pp, t)
        elif a in LEN_KIND:
            pp = after_penalty(pp, t, LEN_KIND[a])
        elif a == "pull":
            hp = True
        elif a == "back":
            hp = False
    for team in waiting_calls(history):
        pp = after_penalty(pp, team, "minor")
    return (home, away, pp, hp, ap)


def waiting_calls(history):
    """Teams the feed shows a waiting delayed call against after `history` (penalty_box rule 9): at most one per
    team (one signal however many players), from a call until the first length or wash-out on that team, or until a
    goal by the other team ends the wait (6.2 a)."""
    waiting = set()
    for e in standing(history):
        a, _, t = e.partition("_")
        if a == "call":
            waiting.add(t)
        elif a in LEN_KIND or a == "wash":
            waiting.discard(t)
        elif a == "goal":
            waiting.discard(OTHER[t])
    return sorted(waiting)


def absorbed(start, history):
    """What the model's own state is once the feed has delivered `history`: the truth, never pulled."""
    home, away, pp, _, _ = truth(start, history)
    return (home, away, pp, False, False)


def row(state, event, pull_window):
    """The next state of the row `event` would select from model state `state`, or None when there is no row."""
    home, away, pp, hp, ap = state
    a, _, t = event.partition("_")
    if a == "goal":
        return (home + (t == "home"), away + (t == "away"), after_goal(pp, t), hp, ap)
    if a in LEN_KIND:
        return (home, away, after_penalty(pp, t, LEN_KIND[a]), hp, ap)
    if event == "pull_home":
        behind = away - home
        return (home, away, pp, True, ap) if pull_window and behind in (1, 2) else None
    return None      # call (length unknown), wash, overturn, back: no row


def aware_row(seen_history, seen, event, pull_window):
    """A selector that knows whether the model already holds the waiting call of the record a length resolves (a
    perfect handover test): then a 2:00 length needs no row (the base price has it) and a longer one needs a
    "replace" row the model does not publish. Otherwise as `row`."""
    a, _, t = event.partition("_")
    if (a in LEN_KIND or a == "wash") and t in waiting_calls(seen_history):
        return seen if a == "len2" else None
    return row(seen, event, pull_window)


def verdict(got, want):
    return "no_row" if got is None else "row_correct" if got == want else "row_wrong"


def run_chains():
    results = Counter()
    aware = Counter()
    worst = []
    max_len = {"even 0-0": 5}
    for name, (start, pull_window) in STARTS.items():
        frontier = [()]
        for length in range(1, max_len.get(name, 4) + 1):
            nxt = []
            for history in frontier:
                for event in EVENTS:
                    if valid(history, event, pull_window):
                        nxt.append(history + (event,))
            frontier = nxt
            if length < 2:
                continue
            for chain in frontier:
                last, want = chain[-1], truth(start, chain)
                for lag in range(0, min(3, length - 1) + 1):
                    seen_history = chain[:length - 1 - lag]
                    seen = absorbed(start, seen_history)
                    got = row(seen, last, pull_window)
                    naive = verdict(got, want)
                    knows = verdict(aware_row(seen_history, seen, last, pull_window), want)
                    results[(length, lag, naive)] += 1
                    aware[(length, lag, knows)] += 1
                    if naive != "row_correct" or knows != "row_correct":
                        worst.append((name, length, lag, naive, knows, " > ".join(chain), seen, got, want))
    with open(os.path.join(HERE, "chains.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["start", "length", "model_lag_events", "verdict", "verdict_call_aware", "chain", "model_state_seen",
                    "row_next_state", "true_state"])
        w.writerows(worst)
    return results, aware, len(worst)


def main():
    full = "--full" in sys.argv
    p = run_pairs(full)
    chains, aware, bad_rows = run_chains()
    lines = ["# State permutations and chains: generated counts", "",
             "Generated by `enumerate_states.py`. Do not edit; run the script again.", "",
             "## Pairs of coarse state classes", "",
             "| | Raw product | Pruned | Left |", "|---|---|---|---|",
             f"| Caller classes | {p['c_raw']:,} | {p['c_raw'] - p['callers']:,} | {p['callers']:,} |",
             f"| Model classes | {p['m_raw']:,} | {p['m_raw'] - p['models']:,} | {p['models']:,} |",
             f"| Pairs | {p['c_raw'] * p['m_raw']:,} | {p['c_raw'] * p['m_raw'] - p['callers'] * p['models']:,} "
             f"| {p['callers'] * p['models']:,} |", "",
             f"Caller classes the rules forbid but the app can still be tapped into: {p['app_only']:,}.", "",
             "### Pruning rules", "", "| Rule | Classes removed |", "|---|---|"]
    for why, n in list(p["c_pruned"].items()) + list(p["m_pruned"].items()):
        lines.append(f"| {why} | {n:,} |")
    total = sum(p["by_class"].values())
    lines += ["", "### Classification of surviving pairs", "",
              "A pair takes the most serious verdict of its dimensions: conflict, then unmappable, then transient. "
              "`hazard` flags (a row that would double count) are listed with the verdicts but do not set the class.", "",
              "| Class | Pairs | Share |", "|---|---|---|"]
    for cls in ORDER:
        lines.append(f"| {cls} | {p['by_class'][cls]:,} | {100 * p['by_class'][cls] / total:.1f}% |")
    lines += ["", f"Distinct verdict signatures: {p['signatures']:,} (see `permutation_signatures.csv`).", "",
              "### Pairs carrying each verdict", "", "| Dimension | Verdict | Note | Pairs |", "|---|---|---|---|"]
    for flag, n in sorted(p["by_flag"].items(), key=lambda kv: -kv[1]):
        d, v, note = flag.split(":", 2)
        lines.append(f"| {d} | {v} | {note} | {n:,} |")
    lines += ["", "### Notifications nhl_pss would raise (owner's rules, 14 Dec; nhl_pss `docs/conflicts.md`)", "",
              "Each pair's verdicts mapped to the notification codes of `docs/conflicts.md`: G and P are conflicts (a "
              "prompt to the caller and a flag on the price), A is a caller event awaiting SportsRadar, W1 a length "
              "SportsRadar has not typed yet. G2, G3, P5 and P6 come from SportsRadar *changing* something (a goal "
              "moved or removed, a penalty removed, a delayed call), which a pair of states cannot show, and A4 from a "
              "caller removal; they are not counted here.", "",
              "| Code | Pairs |", "|---|---|"]
    for code in NOTICE_ORDER:
        if p["by_notice"][code]:
            lines.append(f"| {code} | {p['by_notice'][code]:,} |")
    lines += ["", "| What the pair raises | Pairs | Share |", "|---|---|---|"]
    for head, n in sorted(p["by_headline"].items(), key=lambda kv: -kv[1]):
        lines.append(f"| {head} | {n:,} | {100 * n / total:.1f}% |")
    lines += ["", "## Chains of caller events", "",
              "Each chain is replayed from four start states. The last event selects a next-play row from the model "
              "state as it stands `lag` caller events behind. `row_correct`: the row's next state is the true state. "
              "`row_wrong`: a row exists but prices a different state. `no_row`: the event has no row.", "",
              "| Chain length | Model lag (events) | row_correct | row_wrong | no_row |", "|---|---|---|---|---|"]
    for length in range(2, 6):
        for lag in range(0, 4):
            cells = [chains[(length, lag, v)] for v in ("row_correct", "row_wrong", "no_row")]
            if sum(cells):
                lines.append(f"| {length} | {lag} | {cells[0]:,} | {cells[1]:,} | {cells[2]:,} |")
    tot = Counter()
    for (_, lag, v), n in chains.items():
        tot[(lag, v)] += n
    lines += ["", "| All lengths, by lag | row_correct | row_wrong | no_row |", "|---|---|---|---|"]
    for lag in range(0, 4):
        lines.append(f"| lag {lag} | {tot[(lag, 'row_correct')]:,} | {tot[(lag, 'row_wrong')]:,} | {tot[(lag, 'no_row')]:,} |")
    aware_tot = Counter()
    for (_, lag, v), n in aware.items():
        aware_tot[(lag, v)] += n
    lines += ["", "The same chains with a selector that knows whether the model already holds the waiting delayed call "
              "of the record a length resolves (a perfect handover test): a 2:00 length then needs no row, a longer one "
              "a \"replace\" row the model does not publish.", "",
              "| All lengths, by lag | row_correct | row_wrong | no_row |", "|---|---|---|---|"]
    for lag in range(0, 4):
        lines.append(f"| lag {lag} | {aware_tot[(lag, 'row_correct')]:,} | {aware_tot[(lag, 'row_wrong')]:,} "
                     f"| {aware_tot[(lag, 'no_row')]:,} |")
    lines += ["", f"Rows in `chains.csv` (every chain x lag not `row_correct` under either selector): {bad_rows:,}.", ""]
    with open(os.path.join(HERE, "permutations_summary.md"), "w") as f:
        f.write("\n".join(lines))
    print("\n".join(lines))


if __name__ == "__main__":
    main()
