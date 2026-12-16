// Small helpers shared by the pages, and the schedule page.
'use strict';

const Pages = (() => {
  // The practice game on both schedule pages. Opening it starts the guided tour (tour.js).
  const DEMO_GAME = { game: 'test', home: 'HOM', away: 'AWY' };

  // { game, home, away } from the page's query string.
  function gameParams() {
    const query = new URLSearchParams(location.search);
    return { game: query.get('game') || '', home: query.get('home') || '', away: query.get('away') || '' };
  }

  // The same three parameters as a query string, for the server's game routes.
  function gameQuery(params) {
    return new URLSearchParams({ game: params.game, home: params.home, away: params.away }).toString();
  }

  // Local wall-clock time with milliseconds: HH:MM:SS.mmm
  function formatTime(ms) {
    if (ms == null || ms === '') return '';
    const date = new Date(ms);
    const pad = (n, width = 2) => String(n).padStart(width, '0');
    return pad(date.getHours()) + ':' + pad(date.getMinutes()) + ':' + pad(date.getSeconds()) + '.' + pad(date.getMilliseconds(), 3);
  }

  function webSocketUrl(path) {
    return (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + path;
  }

  // fetch() options with a timeout, where the browser supports it.
  function withTimeout(ms, options = {}) {
    if (typeof AbortSignal !== 'undefined' && AbortSignal.timeout) options.signal = AbortSignal.timeout(ms);
    return options;
  }

  async function getJson(url, options) {
    const response = await fetch(url, Object.assign({ cache: 'no-store' }, options));
    if (!response.ok) throw new Error((await response.text().catch(() => '')).trim() || 'HTTP ' + response.status);
    return response.json();
  }

  // ---------- schedule ----------
  // The list of games and their ids (= Ubiq event ids, which name the logs) come from Ubiq through our server
  // (`schedule`, relative to /caller/ or /trader/; the server holds the credentials).
  // ESPN's public scoreboard only adds the live status text. The browser fetches it because ESPN refuses
  // datacenter IPs, and the list still shows without it.
  const ESPN_SCOREBOARD = 'https://site.api.espn.com/apis/site/v2/sports/hockey/nhl/scoreboard';
  const SIX_HOURS = 6 * 3600 * 1000;

  async function fetchSchedule() {
    const [ubiq, espn] = await Promise.allSettled([getJson('schedule'), getJson(ESPN_SCOREBOARD, withTimeout(5000))]);
    if (ubiq.status === 'rejected') throw ubiq.reason;

    const espnGames = ((espn.status === 'fulfilled' && espn.value.events) || []).map((event) => {
      const game = { startTime: Date.parse(event.date), status: event.status && event.status.type && event.status.type.shortDetail };
      const competitors = (event.competitions && event.competitions[0] && event.competitions[0].competitors) || [];
      for (const competitor of competitors) {
        game[competitor.homeAway === 'home' ? 'home' : 'away'] = Teams.normalize(competitor.team && competitor.team.abbreviation);
      }
      return game;
    });

    const statusWithoutEspn = (game) =>
      game.state === 'STARTED' ? 'Live'
        : game.state === 'FINAL' ? 'Final'
        : new Date(game.startTime).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });

    return {
      date: ubiq.value.date,
      games: (ubiq.value.games || []).map((ubiqGame) => {
        const game = {
          id: ubiqGame.id,
          home: Teams.normalize(ubiqGame.home),
          away: Teams.normalize(ubiqGame.away),
          startTime: ubiqGame.startTime,
          state: ubiqGame.state,
        };
        // Same teams, starting within 6 h of each other (Ubiq's start is a few minutes after ESPN's).
        const match = espnGames.find((espnGame) =>
          espnGame.home === game.home && espnGame.away === game.away && Math.abs(espnGame.startTime - game.startTime) < SIX_HOURS);
        game.status = (match && match.status) || statusWithoutEspn(game);
        return game;
      }),
    };
  }

  function gameLink(params, title, status, extraClass) {
    const link = document.createElement('a');
    link.className = 'game' + (extraClass ? ' ' + extraClass : '');
    link.href = 'game.html?' + gameQuery(params);
    const titleSpan = document.createElement('span');
    titleSpan.textContent = title;
    const statusSpan = document.createElement('span');
    statusSpan.className = 'status';
    statusSpan.textContent = status;
    link.append(titleSpan, statusSpan);
    return link;
  }

  function message(text, className) {
    const paragraph = document.createElement('p');
    paragraph.className = className;
    paragraph.textContent = text;
    return paragraph;
  }

  // ---------- replays (recorded games played again; replay.go) ----------
  // { linked, games, playing }, or null when this server has no replays.
  async function fetchReplays() {
    const response = await fetch('replays', { cache: 'no-store' });
    if (response.status === 404) return null;
    if (!response.ok) throw new Error('HTTP ' + response.status);
    return response.json();
  }

  const matchup = (game) => Teams.normalize(game.away) + ' @ ' + Teams.normalize(game.home);
  const runParams = (run) => ({ game: run.id, home: Teams.normalize(run.home), away: Teams.normalize(run.away) });

  // A tap makes a new run of the game and opens it. It starts once the game page has connected.
  async function openReplay(game, playing, button) {
    if (playing && !confirm(matchup(playing) + ' is still playing. Stop it and start ' + matchup(game) + '?')) return;
    button.disabled = true;
    try {
      const response = await fetch('replays', withTimeout(10000, {
        method: 'POST', body: JSON.stringify({ game: game.id, stopPlaying: !!playing }),
      }));
      if (!response.ok) throw new Error((await response.text()).trim() || 'HTTP ' + response.status);
      location.href = 'game.html?' + gameQuery(runParams(await response.json()));
    } catch (error) {
      button.disabled = false;
      alert('Could not start the replay: ' + error.message);
    }
  }

  // The "Replays" section: the one playing now, then (on the caller page) every recorded game.
  async function renderReplays(container) {
    const onCallerPage = location.pathname.startsWith('/caller/');
    let replays;
    try {
      replays = await fetchReplays();
    } catch (error) {
      replays = { linked: false, games: [], playing: null };
    }
    if (!replays || (!onCallerPage && !replays.playing)) return;
    const heading = document.createElement('h2');
    heading.textContent = 'Replays';
    container.append(heading);
    if (!replays.linked) {
      container.append(message('Replay service offline.', 'dim'));
      return;
    }
    if (replays.playing) container.append(gameLink(runParams(replays.playing), matchup(replays.playing), 'Playing now', 'playing'));
    if (!onCallerPage) return;
    container.append(message('Recorded games, sent as if live. Have the video ready: the puck drops 15 seconds after you open one.', 'dim'));
    for (const game of replays.games) {
      const button = document.createElement('button');
      button.className = 'game';
      const title = document.createElement('span');
      title.textContent = matchup(game);
      const date = document.createElement('span');
      date.className = 'status';
      date.textContent = new Date(game.puckDrop).toLocaleDateString([], { weekday: 'short', day: 'numeric', month: 'short' });
      button.append(title, date);
      button.addEventListener('click', () => openReplay(game, replays.playing, button));
      container.append(button);
    }
  }

  // Fills `container` with today's games, then the demo game and the replays.
  async function renderSchedule(container) {
    const items = document.createDocumentFragment();
    try {
      const schedule = await fetchSchedule();
      const dateLine = document.querySelector('.schedule-date');
      if (dateLine) dateLine.textContent = schedule.date || '';
      if (!schedule.games.length) items.appendChild(message('No NHL games today.', 'dim'));
      for (const game of schedule.games) {
        items.appendChild(gameLink({ game: game.id, home: game.home, away: game.away }, game.away + ' @ ' + game.home, game.status));
      }
    } catch (error) {
      items.appendChild(message('Could not load schedule (' + error.message + '). Pull down / reload to retry.', 'error'));
    }
    items.appendChild(gameLink(DEMO_GAME, 'Demo game', 'Guided tour · ' + DEMO_GAME.away + ' @ ' + DEMO_GAME.home, 'demo'));
    container.replaceChildren(items);
    await renderReplays(container);
  }

  return { DEMO_GAME, gameParams, gameQuery, formatTime, webSocketUrl, withTimeout, renderSchedule };
})();
