// The replay bar on the caller game page: which moment of the recorded game is being sent, so the caller can line up the
// video, and the buttons to correct it. Only for a replay's game id ("<game>-r<n>"); the server says how it stands in a
// `replay` message (replay.go). See ARCHITECTURE.md, "Replays".
'use strict';
const ReplayBar = (() => {
  const run = Pages.gameParams().game;
  const $ = (id) => document.getElementById(id);
  let state = '';          // as the server last said: '' (no answer yet), playing, ended, stopped, busy, failed
  let linked = true;       // the server is connected to the replay service
  let puckDropAt = null;   // by this phone's clock

  // 75 s -> "1:15", 3675 s -> "1:01:15"
  function clock(seconds) {
    const pad = (n) => String(n).padStart(2, '0');
    const hours = Math.floor(seconds / 3600), minutes = Math.floor(seconds / 60) % 60;
    return (hours ? hours + ':' + pad(minutes) : minutes) + ':' + pad(seconds % 60);
  }

  function text() {
    if (state === 'ended') return 'OVER';
    if (state === 'stopped') return 'STOPPED';
    if (state === 'busy') return 'ANOTHER ONE IS PLAYING';
    if (state === 'failed') return 'FAILED';
    if (!linked) return 'SERVICE OFFLINE';
    if (state !== 'playing' || puckDropAt === null) return 'STARTING';
    const sinceDrop = (Date.now() - puckDropAt) / 1000;
    return sinceDrop < 0 ? 'PUCK DROP IN ' + clock(Math.ceil(-sinceDrop)) : clock(Math.floor(sinceDrop));
  }

  function render() {
    $('replay-text').textContent = text();
    const controls = state === 'playing' && linked;
    for (const id of ['replay-back', 'replay-on', 'replay-stop']) $(id).hidden = !controls;
    $('replay-bar').classList.toggle('over', state !== '' && state !== 'playing');
  }

  function update(message) {
    state = message.state || '';
    linked = !!message.linked;
    if (message.puckDropInMs != null) puckDropAt = Date.now() + message.puckDropInMs;
    render();
  }

  function control(action, ms) {
    fetch('/caller/replay-control', Pages.withTimeout(5000, { method: 'POST', body: JSON.stringify({ run, action, ms }) }))
      .catch(() => {}); // the clock on the bar only moves once the replay service has answered
  }

  if (/-r[1-9][0-9]*$/.test(run)) {
    document.body.classList.add('replay');
    $('replay-bar').hidden = false;
    for (const id of ['replay-back', 'replay-on']) $(id).addEventListener('click', () => control('nudge', Number($(id).dataset.ms)));
    $('replay-stop').addEventListener('click', () => { if (confirm('Stop this replay? The game can only be replayed from the start.')) control('stop'); });
    setInterval(render, 200);
    render();
  }
  return { update };
})();
