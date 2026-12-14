// Team colours, logos and team-code aliases, used by the caller page and the schedule pages.
'use strict';

const Teams = (() => {
  // [primary, secondary] colour per team (ESPN's, keyed by the abbreviation the pages use).
  const COLOURS = {
    ANA: ['fc4c02', '000000'], BOS: ['231f20', 'fdb71a'], BUF: ['00468b', 'fdb71a'], CGY: ['dd1a32', '000000'],
    CAR: ['e30426', '000000'], CHI: ['e31937', '000000'], COL: ['860038', '005ea3'], CBJ: ['002d62', 'e31937'],
    DAL: ['20864c', '000000'], DET: ['e30526', 'ffffff'], EDM: ['00205b', 'ff4c00'], FLA: ['e51937', '002d62'],
    LA: ['121212', 'a2aaad'], MIN: ['124734', 'ae122a'], MTL: ['c41230', '013a81'], NSH: ['fdba31', '002d62'],
    NJ: ['e30b2b', '000000'], NYI: ['00529b', 'f47d31'], NYR: ['0056ae', 'e51937'], OTT: ['dd1a32', 'b79257'],
    PHI: ['fe5823', '000000'], PIT: ['000000', 'fdb71a'], SJ: ['00788a', '070707'], SEA: ['000d33', 'a3dce4'],
    STL: ['0070b9', 'fdb71a'], TB: ['003e7e', 'ffffff'], TOR: ['003e7e', 'ffffff'], UTAH: ['000000', '7ab2e1'],
    VAN: ['003e7e', '008752'], VGK: ['344043', 'b4975a'], WSH: ['d71830', '0b1f41'], WPG: ['002d62', 'c41230'],
  };
  // Colours for the demo game and any team code we don't know.
  const FALLBACK_COLOURS = { away: ['2f5fb3', 'e0e0e0'], home: ['b3412f', 'e0e0e0'] };

  // Ubiq / ESPN team codes -> the codes these pages use (the COLOURS keys). Others pass through unchanged.
  const ALIASES = { NJD: 'NJ', SJS: 'SJ', LAK: 'LA', TBL: 'TB', TAM: 'TB', WNP: 'WPG', NAS: 'NSH', WAS: 'WSH', UTA: 'UTAH' };

  function normalize(code) {
    const upper = String(code || '').toUpperCase();
    return ALIASES[upper] || upper;
  }

  function logoUrl(code) {
    return COLOURS[code] ? 'https://a.espncdn.com/i/teamlogos/nhl/500/' + code.toLowerCase() + '.png' : '';
  }

  // ---------- colour maths ----------
  const hexToRgb = (hex) => [0, 2, 4].map((i) => parseInt(hex.slice(i, i + 2), 16));

  // sRGB -> CIE Lab (D65): a colour space where distance matches how different two colours look.
  function rgbToLab([red, green, blue]) {
    const linear = (value) => {
      value /= 255;
      return value > 0.04045 ? ((value + 0.055) / 1.055) ** 2.4 : value / 12.92;
    };
    const [r, g, b] = [linear(red), linear(green), linear(blue)];
    const f = (t) => (t > 0.008856 ? Math.cbrt(t) : 7.787 * t + 16 / 116);
    const x = f((0.4124 * r + 0.3576 * g + 0.1805 * b) / 0.95047);
    const y = f(0.2126 * r + 0.7152 * g + 0.0722 * b);
    const z = f((0.0193 * r + 0.1192 * g + 0.9505 * b) / 1.08883);
    return [116 * y - 16, 500 * (x - y), 200 * (y - z)];
  }

  const colourDifference = (rgbA, rgbB) => {
    const labA = rgbToLab(rgbA), labB = rgbToLab(rgbB);
    return Math.hypot(labA[0] - labB[0], labA[1] - labB[1], labA[2] - labB[2]);
  };

  // Pastel version of a team colour: blend 45% toward a soft white. This also lifts very dark colours
  // (PIT, UTAH, LA, BOS, navy teams) so a card still reads on the grey page.
  const pastel = (hex) => hexToRgb(hex).map((value) => Math.round(value + (240 - value) * 0.45));

  // Background, readable text colour and logo for one team.
  function cardLook(code, rgb) {
    const brightness = (0.299 * rgb[0] + 0.587 * rgb[1] + 0.114 * rgb[2]) / 255;
    return {
      background: 'rgb(' + rgb.join(',') + ')',
      text: brightness > 0.6 ? '#2b2c2f' : '#f0f0f0',
      logo: logoUrl(code),
    };
  }

  // Using a secondary colour costs points, so primaries win unless they clash. A black secondary only
  // becomes a flat grey once made pastel, so it costs more.
  const secondaryPenalty = (hex, isSecondary) => (!isSecondary ? 0 : hex === '000000' ? 40 : 20);

  // Colours for a matchup: each team's primary or secondary, whichever pair looks most different.
  // Returns { home: {background, text, logo}, away: {…} }.
  function matchupLooks(homeCode, awayCode) {
    const homeRaw = COLOURS[homeCode] || FALLBACK_COLOURS.home;
    const awayRaw = COLOURS[awayCode] || FALLBACK_COLOURS.away;
    let best = null;
    for (let h = 0; h < 2; h++) {
      for (let a = 0; a < 2; a++) {
        const homeRgb = pastel(homeRaw[h]), awayRgb = pastel(awayRaw[a]);
        const score = colourDifference(homeRgb, awayRgb) - secondaryPenalty(homeRaw[h], h === 1) - secondaryPenalty(awayRaw[a], a === 1);
        if (!best || score > best.score) best = { score, homeRgb, awayRgb };
      }
    }
    return { home: cardLook(homeCode, best.homeRgb), away: cardLook(awayCode, best.awayRgb) };
  }

  return { normalize, matchupLooks };
})();
