// Prompts in words: the text of a prompt card (caller page) and of a prompt's row (trader page), and the `context`
// snapshot a sender attaches. No game logic here: what a prompt does is in rules.js, "Prompts".
'use strict';

const Prompts = (() => {
  const ordinal = (n) => n + (n % 100 >= 11 && n % 100 <= 13 ? 'th' : ['th', 'st', 'nd', 'rd'][n % 10] || 'th');
  const lengthLabel = (outcome) => Rules.OUTCOME_LABELS[outcome] || outcome || '?';
  const isOpenPenalty = (penalty) => penalty.delayed || !penalty.outcome;
  const scoreText = (score, teamNames) => teamNames.away + ' ' + score.away + '-' + score.home + ' ' + teamNames.home;

  // The sender's view of the game, from a caller state (what the trader page shows). `subject` = { kind, seq?, ref? }
  // of the record the prompt is about, to say which of several it means: "the 2nd of 2 penalties".
  // goalSeqs = the seqs of the standing goal events, oldest first.
  function contextFromState(state, atSeq, subject, goalSeqs) {
    const open = (state.penalties || []).filter(isOpenPenalty);
    const context = {
      atSeq: atSeq || undefined,
      period: state.period,
      score: { home: state.score.home, away: state.score.away },
      penalties: open.map((penalty) => ({
        team: penalty.team, delayed: penalty.delayed || undefined, outcome: penalty.outcome || undefined, ref: penalty.id,
      })),
    };
    if (subject && subject.kind === 'penalty') {
      const index = open.findIndex((penalty) => penalty.id === subject.ref);
      if (index >= 0 && open.length > 1) context.subject = { kind: 'penalty', team: open[index].team, ordinal: index + 1, of: open.length };
    } else if (subject && subject.kind === 'goal' && goalSeqs) {
      const index = goalSeqs.indexOf(subject.seq);
      if (index >= 0 && goalSeqs.length > 1) context.subject = { kind: 'goal', ordinal: index + 1, of: goalSeqs.length };
    }
    return context;
  }

  // One short line from a context: "BUF 1-1 OTT · P2 · delayed penalty on BUF". Every part is optional.
  function contextLine(context, teamNames) {
    if (!context) return '';
    const parts = [];
    if (context.score) parts.push(scoreText(context.score, teamNames));
    if (context.period) parts.push(Rules.periodLabel(context.period));
    if (context.penalties) {
      parts.push(context.penalties.length ? context.penalties.map((penalty) =>
        (penalty.delayed ? 'delayed penalty on ' : 'penalty on ') + (teamNames[penalty.team] || '?') +
        (penalty.outcome ? ' (' + lengthLabel(penalty.outcome) + ')' : penalty.delayed ? '' : ' (length ?)')).join(', ') : 'no open penalty');
    }
    if (context.note) parts.push(context.note);
    return parts.join(' · ');
  }

  // What differs between the sender's snapshot and the caller's state now: "since then: BUF 2-1 OTT". '' if nothing.
  function sinceLine(context, state, teamNames) {
    if (!context || !state) return '';
    const parts = [];
    if (context.score && (context.score.home !== state.score.home || context.score.away !== state.score.away)) parts.push(scoreText(state.score, teamNames));
    if (context.period && context.period !== state.period) parts.push(Rules.periodLabel(state.period));
    if (context.penalties) {
      const key = (list) => list.map((penalty) => penalty.team + ':' + (penalty.delayed ? 'up' : '') + ':' + (penalty.outcome || '')).sort().join('|');
      const now = (state.penalties || []).filter(isOpenPenalty);
      if (key(context.penalties) !== key(now)) parts.push(contextLine({ penalties: now }, teamNames));
    }
    return parts.length ? 'since then: ' + parts.join(' · ') : '';
  }

  // "the 2nd penalty", "the goal at 14:02", "the penalty".
  function subjectText(prompt, kind, eventsBySeq) {
    const subject = prompt.context && prompt.context.subject;
    if (subject && subject.kind === kind && subject.ordinal) return 'the ' + ordinal(subject.ordinal) + ' ' + kind;
    const event = eventsBySeq && prompt.about && eventsBySeq[prompt.about.seq];
    return 'the ' + kind + (event && event.tappedAt ? ' at ' + Pages.formatTime(event.tappedAt).slice(0, 5) : '');
  }

  // The card for one prompt record (from Rules.applyEvents(...).prompts):
  // { asker, context, since, question, text, status, buttons: [{ answer, label }] }.
  function cardText(record, state, teamNames, eventsBySeq) {
    const prompt = record.prompt;
    const theirs = prompt.theirs;
    const name = (team) => teamNames[team] || String(team);
    const notMine = (value) => (record.current !== undefined && record.current !== null && !record.matches ? ', not ' + value(record.current) : '');
    const penaltyTeam = () => {
      const penalty = (state.penalties || []).find((each) => each.id === (prompt.about && prompt.about.ref));
      return penalty ? name(penalty.team) + ' ' : '';
    };
    let question = '';
    let known = true;
    switch (prompt.field) {
      case 'goal_team': question = 'confirm ' + subjectText(prompt, 'goal', eventsBySeq) + ' is for ' + name(theirs) + notMine(name) + '.'; break;
      case 'extra_goal': question = subjectText(prompt, 'goal', eventsBySeq) + (record.current ? ' for ' + name(record.current) : '') + ' should not be there.'; break;
      case 'missing_goal': question = 'a goal for ' + name(theirs && theirs.team ? theirs.team : theirs) + ' is missing.'; break;
      case 'penalty_team': question = 'confirm ' + subjectText(prompt, 'penalty', eventsBySeq) + ' is on ' + name(theirs) + notMine(name) + '.'; break;
      case 'penalty_outcome':
        question = 'confirm ' + subjectText(prompt, 'penalty', eventsBySeq).replace('penalty', penaltyTeam() + 'penalty') + ' is ' + lengthLabel(theirs) +
          (record.subject === 'present' && !record.matches ? ', not ' + (record.current ? lengthLabel(record.current) : 'unset') : '') + '.';
        break;
      case 'extra_penalty': question = subjectText(prompt, 'penalty', eventsBySeq) + (record.current ? ' on ' + name(record.current) : '') + ' should not be there.'; break;
      case 'missing_penalty': {
        const team = theirs && theirs.team ? theirs.team : theirs;
        question = 'a penalty on ' + name(team) + (theirs && theirs.outcome ? ' (' + lengthLabel(theirs.outcome) + ')' : '') + ' is missing.';
        break;
      }
      case 'score': question = 'confirm the score is ' + (theirs ? scoreText(theirs, teamNames) : '?') + notMine((score) => scoreText(score, teamNames)) + '.'; break;
      case 'period': question = 'confirm it is ' + Rules.periodLabel(theirs) + notMine(Rules.periodLabel) + '.'; break;
      default: known = false;
    }
    let status = '';
    let buttons;
    if (!known) buttons = [{ answer: Rules.ANSWER.KEEP_MINE, label: 'GOT IT' }];
    else if (record.subject === 'gone' && !record.matches) {
      status = 'You have undone or removed it since.';
      buttons = [{ answer: Rules.ANSWER.KEEP_MINE, label: 'GOT IT' }];
    } else if (record.matches) {
      status = 'Your screen already has this.';
      buttons = [{ answer: Rules.ANSWER.KEEP_MINE, label: 'DISMISS' }, { answer: Rules.ANSWER.ACCEPT_THEIRS, label: 'CONFIRM' }];
    } else buttons = [{ answer: Rules.ANSWER.KEEP_MINE, label: 'KEEP MINE' }, { answer: Rules.ANSWER.ACCEPT_THEIRS, label: 'ACCEPT' }];
    return {
      asker: record.from === 'pss' ? 'Model' : 'Trader',
      context: contextLine(prompt.context, teamNames),
      since: sinceLine(prompt.context, state, teamNames),
      question, text: prompt.text || '', status, buttons,
    };
  }

  // One line for lists: "Trader asks: confirm the 2nd penalty is on BUF, not OTT."
  function sentence(card) {
    const said = [card.question, card.text].filter(Boolean).join(' ');
    return card.asker + (card.question ? ' asks: ' : ' says: ') + said;
  }

  return { contextFromState, contextLine, sinceLine, cardText, sentence };
})();
