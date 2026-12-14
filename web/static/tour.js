// Demo game guided tour (Intro.js, loaded only here). Starts every time the demo game is opened, on the caller or the
// trader page. On the caller page each step shows a scripted game through window.CallerTour (caller.js): nothing in the
// tour is saved or sent, and the real demo game comes back at the end.
'use strict';
(() => {
  if (Pages.gameParams().game !== Pages.DEMO_GAME.game) return;
  const onCallerPage = document.body.classList.contains('caller');
  if (onCallerPage && !window.CallerTour) return;

  // Events used to build the scripted states (away team on the left).
  const E = Rules.EVENT;
  const sidesConfirmed = { type: E.SIDES_CONFIRMED, leftTeam: 'away' };
  const danger = { type: E.DANGER };
  const awayPenalty = { type: E.PENALTY_CALLED, team: 'away' };          // id p<seq>
  const firstPenaltyEnded = { type: E.DELAYED_PENALTY_ENDED, ref: 'p3' };       // the penalty tapped third, after sides and danger
  const awayGoal = { type: E.GOAL, team: 'away' };
  const puckLive = { type: E.PUCK_LIVE };
  const homeGoaliePulled = { type: E.GOALIE_PULLED, team: 'home' };
  const reviewOn = { type: E.REVIEW_ON };
  const overtime = { type: E.PERIOD_CHANGED, period: 'OT' };
  const awayPossession = { type: E.POSSESSION, team: 'away' };
  const shootout = { type: E.PERIOD_CHANGED, period: 'SHOOTOUT' };
  const awayShooting = { type: E.SHOOTOUT_SHOOTER, team: 'away' };
  const shotStarted = { type: E.SHOOTOUT_SHOT_STARTED };

  const CALLER_STEPS = [
    { events: [], title: 'Demo game',
      intro: 'This tour walks you through the caller app with a pretend game. <b>Nothing in the tour is sent.</b><br><br>' +
        'Afterwards the demo game is yours to practise on: those taps do go to traders, who can watch them under <b>Demo game</b>.' },
    { events: [], element: '#sides', title: 'Sides',
      intro: 'Every game starts here. Set the teams the way <b>you</b> see them from your seat.' },
    { events: [], element: '#flip-button', title: 'Flip', intro: 'Swaps the two teams.' },
    { events: [], element: '#confirm-sides-button', title: 'Confirm',
      intro: 'Locks the sides in and opens the game screen. The team buttons swap ends by themselves every period.' },
    { events: [sidesConfirmed], element: '#header', title: 'Header',
      intro: '<b>‹ Games</b> goes back to today\'s schedule. The middle shows the matchup.' },
    { events: [sidesConfirmed], element: '#period-select', title: 'Period',
      intro: 'Change it at the start of each period. <b>OT</b> swaps DANGER / SAFE for possession buttons; <b>SHO</b> opens the shootout screen.' },
    { events: [sidesConfirmed], element: '#connection-status', title: 'Connection',
      intro: '<b>LIVE</b>: every tap has reached the server. <b>SENDING</b> / <b>OFFLINE · QUEUED</b>: taps are kept on the phone ' +
        'and sent as soon as signal returns. Keep calling.' },
    { events: [sidesConfirmed], element: '#last-action', title: 'Last action', intro: 'Your last tap and its time.' },
    { events: [sidesConfirmed, danger], element: '#danger-safe-row', title: 'Danger / safe',
      intro: '<b>DANGER</b> (red) or <b>SAFE</b> (green): the one in force is filled. A goal or a penalty switches to DANGER by itself; only <b>SAFE</b> switches it back.' },
    { events: [sidesConfirmed, danger, awayPenalty], element: '#penalty-row', title: 'Penalty',
      intro: 'Tap <b>PENALTY</b> on the team the arm goes up for. Every tap adds one more penalty, so two players on one call are two taps. ' +
        'The length picker opens straight away: pick it if you know it, or tap <b>LATER</b> (or outside the box) and carry on. ' +
        'Each penalty shows as a chip underneath. Nothing waits for a length.' },
    { events: [sidesConfirmed, danger, awayPenalty, awayPenalty, firstPenaltyEnded], element: '#penalty-row',
      title: 'Arm down and length',
      intro: 'Tap a chip to open it. <b>ARM DOWN</b> when that delayed call is over. <b>PUCK DEAD</b> also brings down every arm whose length is set, and so does setting the length after PUCK DEAD. ' +
        'Pick the length (<b>2</b>, <b>4</b>, <b>5</b> or <b>NO</b> penalty) whenever you know it, before or after ARM DOWN. ' +
        'The chip goes once the arm is down and the length is set.' },
    { events: [sidesConfirmed, awayGoal], element: '#goal-row', title: 'Goal', intro: 'Tap the team that scored. The score is on the button.' },
    { events: [sidesConfirmed, puckLive], element: '#puck-button', title: 'Puck dead / live',
      intro: 'One button: tap it when play starts (<b>PUCK LIVE</b>, filled) and again at every whistle (<b>PUCK DEAD</b>). The game starts dead. It has nothing to do with DANGER / SAFE.' },
    { events: [sidesConfirmed, homeGoaliePulled], element: '#goalie-bar', title: 'Pulled goalie',
      intro: 'Tap <b>PULLED GOALIE</b>, then the team whose goalie has gone for the extra skater. The bar stays lit amber until you open it again and tap that team when the goalie is back.' },
    { events: [sidesConfirmed, awayGoal, reviewOn], element: '#review-button', title: 'Potential review',
      intro: 'Tap <b>REVIEW</b> (top bar) when a goal or call may be reviewed. It stays lit amber until you tap it again.' },
    { events: [sidesConfirmed, overtime, awayPossession], element: '#possession-row', title: 'Overtime',
      intro: 'In OT the top row shows possession instead: tap the team that has the puck.' },
    { events: [sidesConfirmed, shootout], element: '#shooter-row', title: 'Shootout: shooter',
      intro: 'In the shootout, tap the team that is shooting. After each attempt the other team is picked for you.' },
    { events: [sidesConfirmed, shootout, awayShooting], element: '#shot-start-button', title: 'Shot start',
      intro: 'Tap when the shooter takes the puck off the red line.' },
    { events: [sidesConfirmed, shootout, awayShooting, shotStarted], element: '#shootout-result-row', title: 'Goal?',
      intro: '<b>YES</b> or <b>NO</b> once the attempt is over.' },
    { events: [sidesConfirmed, awayGoal], element: '#undo-button', title: 'Undo',
      intro: 'Takes back the last action and shows which one. Tap again to go further back. Use it for every mistake.' },
    { events: [sidesConfirmed, awayGoal], title: 'Ready',
      intro: 'That\'s the caller. Tap <b>Start practising</b> to use the demo game. Open <b>Demo game</b> again to replay this tour.' },
  ];

  const TRADER_STEPS = [
    { title: 'Demo game',
      intro: 'This is the trader view: it follows the caller\'s taps live. Tap <b>Demo game</b> on a phone in the caller app to send some.' },
    { element: '#game-title', title: 'Game', intro: 'The game you are watching. <b>‹ Games</b> goes back to today\'s schedule.' },
    { element: '#caller-status', title: 'Caller',
      intro: 'Whether the caller\'s phone is connected, and since when it has been away if it isn\'t.' },
    { element: '#feed-status', title: 'Feed', intro: 'This browser\'s own connection; it reconnects by itself.' },
    { element: '#game-state', title: 'Game state',
      intro: 'Score, the period, danger / safe, puck live / dead, possession in OT, and the shooter and shootout goals in a shootout.' },
    { element: '#last-event', title: 'Last event', intro: 'The latest call and when the server got it. Undos show in red.' },
    { element: '#event-log', title: 'Event log',
      intro: 'Every call, newest first: phone tap time, server time, when this browser got it, and the delay. Undone calls are struck through.' },
    { title: 'Ready', intro: 'That\'s the trader view. Open <b>Demo game</b> again to replay this tour.' },
  ];

  const loadIntoHead = (element) => new Promise((done) => {
    element.onload = element.onerror = done;
    document.head.appendChild(element);
  });
  const stylesheet = Object.assign(document.createElement('link'), { rel: 'stylesheet', href: '/static/introjs.min.css' });
  const script = Object.assign(document.createElement('script'), { src: '/static/intro.min.js' });

  Promise.all([loadIntoHead(stylesheet), loadIntoHead(script)]).then(() => {
    if (!window.introJs) { // Intro.js failed to load: give the caller their game back
      if (onCallerPage) window.CallerTour.end();
      return;
    }
    const steps = onCallerPage ? CALLER_STEPS : TRADER_STEPS;
    if (onCallerPage) window.CallerTour.show(steps[0].events);
    const tour = introJs.tour().setOptions({
      steps, theme: 'dark', tooltipRenderAsHtml: true, disableInteraction: true, exitOnOverlayClick: false,
      showBullets: false, showProgress: true, scrollToElement: !onCallerPage,
      nextLabel: 'Next', prevLabel: 'Back', doneLabel: onCallerPage ? 'Start practising' : 'Done',
    });
    if (onCallerPage) {
      // Intro.js hands back a deep copy of the step that turns arrays into objects, so take the events from our own
      // list (step.step is 1-based).
      tour.onBeforeChange((element, number, direction, step) => {
        window.CallerTour.show(steps[step.step - 1].events);
        return true;
      });
      tour.onExit(() => window.CallerTour.end());
    }
    tour.start();
  });
})();
