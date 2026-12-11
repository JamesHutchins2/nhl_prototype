// Demo game guided tour (intro.js, loaded only here). Starts each time the demo game (NBA.DEMO) is opened,
// on the caller or the trader page. On the caller page each step shows a scripted game state through
// window.CallerTour (caller.js): nothing in the tour is saved or sent, and the real demo game comes back at the end.
'use strict';
(() => {
  if (NBA.params().g !== NBA.DEMO.g) return;
  const caller = document.body.classList.contains('caller');
  if (caller && !window.CallerTour) return;
  const A = NBA.DEMO.a, H = NBA.DEMO.h;

  // Scripted states (event codes, see ARCHITECTURE.md). Away team on the left.
  const CALLER = [
    { state: [], title: 'Demo game',
      intro: 'This tour walks you through the caller app with a pretend game. <b>Nothing in the tour is sent.</b><br><br>' +
        'Afterwards the demo game is yours to practise on: those taps do go to traders, who can watch them under <b>Demo game</b>.' },
    { state: [], element: '#sides', title: 'Sides',
      intro: 'Every game starts here. Set the teams the way <b>you</b> see them from your seat.' },
    { state: [], element: '#flip', title: 'Flip', intro: 'Swaps the two teams.' },
    { state: [], element: '#confirm', title: 'Confirm',
      intro: 'Locks the sides in and opens the game screen. The team buttons swap ends by themselves every period.' },
    { state: ['LA'], element: 'body > .hd', title: 'Header',
      intro: '<b>‹ Games</b> goes back to today\'s schedule. The middle shows the matchup.' },
    { state: ['LA'], element: '#q', title: 'Period',
      intro: 'Change it at the start of each period. <b>OT</b> swaps DANGER / SAFE for possession buttons; <b>SHO</b> opens the shootout screen.' },
    { state: ['LA'], element: '#conn', title: 'Connection',
      intro: '<b>LIVE</b>: every tap has reached the server. <b>SENDING</b> / <b>OFFLINE · QUEUED</b>: taps are kept on the phone ' +
        'and sent as soon as signal returns. Keep calling.' },
    { state: ['LA'], element: '#last', title: 'Last action', intro: 'Your last tap and its time.' },
    { state: ['LA', 'D1'], element: '#dz', title: 'Danger / safe',
      intro: '<b>DANGER</b> (red) or <b>SAFE</b> (green): the one in force is filled. A goal or a delayed penalty switches to DANGER by itself; only <b>SAFE</b> switches it back.' },
    { state: ['LA', 'D1', 'DPA1'], element: '#dp', title: 'Delayed penalty',
      intro: 'Tap the team the delayed penalty is on as soon as the arm goes up. It stays lit (<b>ACTIVE</b>) until you tap it again to end it; then pick the penalty length (<b>2</b>, <b>4</b> or <b>5</b> min).' },
    { state: ['LA', 'GA'], element: '#gl', title: 'Goal', intro: 'Tap the team that scored. The score is on the button.' },
    { state: ['LA', 'PL1'], element: '#pk', title: 'Puck dead / live',
      intro: 'One button: tap it when play starts (<b>PUCK LIVE</b>, filled) and again at every whistle (<b>PUCK DEAD</b>). The game starts dead. It has nothing to do with DANGER / SAFE.' },
    { state: ['LA', 'GPH1'], element: '#gp', title: 'Pulled goalie',
      intro: 'Tap <b>PULLED GOALIE</b>, then the team whose goalie has gone for the extra skater. The bar stays lit amber until you open it again and tap that team when the goalie is back.' },
    { state: ['LA', 'GA', 'RV1'], element: '#rv', title: 'Potential review',
      intro: 'Tap <b>REVIEW</b> (top bar) when a goal or call may be reviewed. It stays lit amber until you tap it again.' },
    { state: ['LA', 'Q4', 'A'], element: '#poss', title: 'Overtime',
      intro: 'In OT the top row shows possession instead: tap the team that has the puck.' },
    { state: ['LA', 'Q5'], element: '#kp', title: 'Shootout: shooter',
      intro: 'In the shootout, tap the team that is shooting. After each attempt the other team is picked for you.' },
    { state: ['LA', 'Q5', 'SA'], element: '#ss', title: 'Shot start', intro: 'Tap when the shooter takes the puck off the red line.' },
    { state: ['LA', 'Q5', 'SA', 'SS'], element: '#yn', title: 'Goal?', intro: '<b>YES</b> or <b>NO</b> once the attempt is over.' },
    { state: ['LA', 'GA'], element: '#undo', title: 'Undo',
      intro: 'Takes back the last action and shows which one. Tap again to go further back. Use it for every mistake.' },
    { state: ['LA', 'GA'], title: 'Ready',
      intro: 'That\'s the caller. Tap <b>Start practising</b> to use the demo game. Open <b>Demo game</b> again to replay this tour.' },
  ];

  const TRADER = [
    { title: 'Demo game',
      intro: 'This is the trader view: it follows the caller\'s taps live. Tap <b>Demo game</b> on a phone in the caller app to send some.' },
    { element: '.top h1', title: 'Game', intro: 'The game you are watching. <b>‹ Games</b> goes back to today\'s schedule.' },
    { element: '#callerPill', title: 'Caller',
      intro: 'Whether the caller\'s phone is connected, and since when it has been away if it isn\'t.' },
    { element: '#feedPill', title: 'Feed', intro: 'This browser\'s own connection; it reconnects by itself.' },
    { element: '.state', title: 'Game state',
      intro: 'Score, the period, danger / safe, puck live / dead, possession in OT, and the shooter and shootout goals in a shootout.' },
    { element: '#last', title: 'Last event', intro: 'The latest call and when the server got it. Undos show in red.' },
    { element: '.log', title: 'Event log',
      intro: 'Every call, newest first: phone tap time, server time, when this browser got it, and the delay. Undone calls are struck through.' },
    { title: 'Ready', intro: 'That\'s the trader view. Open <b>Demo game</b> again to replay this tour.' },
  ];

  const load = (el) => new Promise((ok) => { el.onload = el.onerror = ok; document.head.appendChild(el); });
  const css = Object.assign(document.createElement('link'), { rel: 'stylesheet', href: '/static/introjs.min.css' });
  const js = Object.assign(document.createElement('script'), { src: '/static/intro.min.js' });

  Promise.all([load(css), load(js)]).then(() => {
    if (!window.introJs) { if (caller) window.CallerTour.end(); return; }
    const steps = caller ? CALLER : TRADER;
    if (caller) window.CallerTour.show(steps[0].state);
    const tour = introJs.tour().setOptions({
      steps, theme: 'dark', tooltipRenderAsHtml: true, disableInteraction: true, exitOnOverlayClick: false,
      showBullets: false, showProgress: true, scrollToElement: !caller,
      nextLabel: 'Next', prevLabel: 'Back', doneLabel: caller ? 'Start practising' : 'Done',
    });
    if (caller) {
      // intro.js hands back a deep copy that turns arrays into objects: take the state from our own list (step.step is 1-based).
      tour.onBeforeChange((el, n, dir, step) => { window.CallerTour.show(steps[step.step - 1].state); return true; });
      tour.onExit(() => window.CallerTour.end());
    }
    tour.start();
  });
})();
