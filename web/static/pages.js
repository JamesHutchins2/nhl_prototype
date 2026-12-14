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

  // Fills `container` with today's games, then the demo game.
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
  }

  return { DEMO_GAME, gameParams, gameQuery, formatTime, webSocketUrl, withTimeout, renderSchedule };
})();
