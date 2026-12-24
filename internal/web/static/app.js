// Sherwood's only page script. It keeps the way back,
// lets you read a chart with a finger, and keeps an open page's figures
// current. It registers the service worker, which keeps
// the app's shell (styles, script, manifest and icons) so the installed app
// opens quickly; the worker never stores a page or any data. It goes to a
// notification's view when the worker asks. On Settings it also turns on
// notifications: it asks the browser for a push subscription and posts it to
// sherwood with the page's anti-forgery token.
'use strict';

if ('serviceWorker' in navigator) {
  window.addEventListener('load', function () {
    navigator.serviceWorker.register('/sw.js', { scope: '/' }).catch(function () {
      // Without the worker the app still works; it just fetches its shell
      // from the NAS each time.
    });
  });
}

// Tapping a notification while the app is open: the worker names the view and
// this page goes there, loading it fresh even when it is the one showing. The
// path is held to one of the app's own views, as in the worker. Until the view
// arrives the page says it is opening, so the old one is not taken for it.
if ('serviceWorker' in navigator) {
  navigator.serviceWorker.addEventListener('message', function (event) {
    const path = event.data && event.data.open;
    if (typeof path !== 'string' || !/^\/[a-z]{0,20}$/.test(path)) {
      return;
    }
    if (event.ports[0]) {
      event.ports[0].postMessage('going');
    }
    leaveNext({ trail: [] });
    const main = document.getElementById('main');
    if (main) {
      const note = document.createElement('p');
      note.setAttribute('role', 'status');
      note.textContent = 'Opening…';
      main.replaceChildren(note);
    }
    // Going back to this page brings its own content back.
    window.addEventListener('pageshow', function (shown) {
      if (shown.persisted) {
        window.location.reload();
      }
    });
    window.location.assign(path);
  });
  navigator.serviceWorker.startMessages();
}

// An iPhone shows a tap's :active style only on a page that listens for touches.
document.addEventListener('touchstart', function () {}, { passive: true });

// The bar's back link goes to the page you came from. Each page in the
// browser's history keeps its own trail, the pages that led to it, so the
// phone's own back gesture never puts it out of step. The tabs start afresh;
// a page's own switches (its segments, ranges and buttons) stay in place.
const BACK_NEXT = 'sherwood-next';
const LONGEST_TRAIL = 20;

function pageName() {
  return document.title.replace(/ · Sherwood$/, '');
}

function readNext() {
  try {
    const next = JSON.parse(sessionStorage.getItem(BACK_NEXT));
    sessionStorage.removeItem(BACK_NEXT);
    return next;
  } catch (e) {
    return null;
  }
}

function leaveNext(next) {
  try {
    sessionStorage.setItem(BACK_NEXT, JSON.stringify(next));
  } catch (e) {
    // Without storage the bar keeps the server's back link.
  }
}

(function setUpBack() {
  const back = document.getElementById('back');
  if (!back) {
    return;
  }
  const next = readNext();
  if (!history.state || !history.state.trail) {
    history.replaceState({ trail: (next && next.trail) || [], direct: Boolean(next && next.direct) }, '');
    if (next && next.y && !window.location.hash) {
      window.scrollTo(0, next.y);
    }
  }
  const here = function () { return history.state || { trail: [], direct: false }; };
  const last = here().trail[here().trail.length - 1];
  if (last) {
    back.href = last.href;
    back.querySelector('.back-name').textContent = last.name;
    back.hidden = false;
  }

  document.addEventListener('click', function (event) {
    const link = event.target.closest('a[href]');
    if (!link || event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey ||
        event.shiftKey || event.altKey || link.target || link.origin !== window.location.origin) {
      return;
    }
    const trail = here().trail;
    if (link === back) {
      if (here().direct) {
        // The page before this one in the history is that page, as you left it.
        event.preventDefault();
        history.back();
      } else if (last) {
        leaveNext({ trail: trail.slice(0, -1), y: last.y });
      }
      return;
    }
    if (link.pathname === window.location.pathname && link.search === window.location.search && link.hash) {
      return; // a place on this page
    }
    if (link.closest('.views')) {
      leaveNext({ trail: [] });
    } else if (link.pathname === window.location.pathname || link.closest('.segments')) {
      leaveNext({ trail: trail });
    } else {
      const from = { href: window.location.pathname + window.location.search, name: pageName(), y: Math.round(window.scrollY) };
      leaveNext({ trail: trail.concat(from).slice(-LONGEST_TRAIL), direct: true });
    }
  });
  // A button comes back to the page it is on.
  document.addEventListener('submit', function () {
    leaveNext({ trail: here().trail });
  });
})();

// A link to a folded part of a page opens it.
function unfold() {
  if (!window.location.hash) {
    return;
  }
  const part = document.getElementById(window.location.hash.slice(1));
  for (let el = part; el; el = el.parentElement) {
    if (el.tagName === 'DETAILS') {
      el.open = true;
    }
  }
  if (part && part.tagName === 'DETAILS') {
    part.scrollIntoView();
  }
}
window.addEventListener('hashchange', unfold);
unfold();

// Holdings' strategies stand on one line that slides: bring the chosen one in
// view.
const books = document.getElementById('books');
if (books) {
  const chosen = books.querySelector('[aria-current]');
  if (chosen) {
    const strip = books.getBoundingClientRect();
    const link = chosen.getBoundingClientRect();
    books.scrollLeft += link.left - strip.left - (strip.width - link.width) / 2;
  }
}

// Touching a chart reads the point under the finger. The server wrote what to
// say for every point into the chart (data-read); this finds the nearest one,
// marks it and says it. The arrow keys move the mark too. The mark stays after
// the finger lifts, until you touch somewhere else.
const SVG = 'http://www.w3.org/2000/svg';
let marked = null; // the chart being read, if any

function shape(name, className, attributes) {
  const el = document.createElementNS(SVG, name);
  el.setAttribute('class', className);
  Object.keys(attributes).forEach(function (key) { el.setAttribute(key, attributes[key]); });
  return el;
}

function part(className, text) {
  const el = document.createElement('span');
  el.className = className;
  el.textContent = text;
  return el;
}

function moveClass(text) {
  return 'delta ' + (text[0] === '+' ? 'delta--up' : text[0] === '\u2212' ? 'delta--down' : 'delta--flat');
}

function setUpChart(figure) {
  const svg = figure.querySelector('.chart-svg');
  const say = figure.querySelector('.chart-read');
  let read;
  try {
    read = JSON.parse(figure.dataset.read);
  } catch (e) {
    return;
  }
  if (!svg || !say || !read.x || read.x.length < 2) {
    return;
  }
  const hint = say.textContent;
  const height = svg.viewBox.baseVal.height;
  const width = svg.viewBox.baseVal.width;
  const mark = shape('g', 'chart-mark', {});
  let at = -1;
  let line = -1; // which line beside the first is named
  say.hidden = false;
  svg.append(mark);
  figure.tabIndex = 0;
  figure.setAttribute('role', 'slider');
  figure.setAttribute('aria-label', 'Points on the chart');
  figure.setAttribute('aria-valuemin', '0');
  figure.setAttribute('aria-valuemax', String(read.x.length - 1));
  figure.setAttribute('aria-valuenow', String(read.x.length - 1));
  figure.setAttribute('aria-valuetext', hint);

  function clear() {
    mark.replaceChildren();
    say.textContent = hint;
    at = -1;
    if (marked && marked.figure === figure) {
      marked = null;
    }
  }

  function show(i, y) {
    // Beside the first line, name the one nearest the finger.
    let near = line;
    if (y !== null) {
      let best = Infinity;
      near = -1;
      read.l.forEach(function (l, n) {
        const d = Math.abs(l.y[i] - y);
        if (n > 0 && l.y[i] >= 0 && d < best) {
          best = d;
          near = n;
        }
      });
    }
    if (i === at && near === line && marked) {
      return;
    }
    at = i;
    line = near;
    marked = { figure: figure, clear: clear };
    mark.replaceChildren(shape('line', 'chart-cross', { x1: read.x[i], x2: read.x[i], y1: 0, y2: height }));
    const words = [read.t[i]];
    say.replaceChildren(part('chart-read-when', read.t[i]));
    read.l.forEach(function (l, n) {
      if (l.y[i] < 0 || (n > 0 && n !== near)) {
        return;
      }
      const dot = shape('g', l.c || '', {});
      dot.append(shape('circle', 'chart-halo', { cx: read.x[i], cy: l.y[i], r: 20 }),
        shape('circle', 'chart-dot', { cx: read.x[i], cy: l.y[i], r: 10 }));
      mark.append(dot);
      const row = part('chart-read-line', '');
      if (l.n) {
        row.append(part('chart-read-name', l.n));
        words.push(l.n);
      }
      if (l.v && l.v[i]) {
        row.append(part('chart-read-value', l.v[i]));
        words.push(l.v[i]);
      }
      if (l.p[i]) {
        row.append(part(moveClass(l.p[i]), l.p[i]));
        words.push(l.p[i]);
      }
      say.append(row);
    });
    figure.setAttribute('aria-valuenow', String(i));
    figure.setAttribute('aria-valuetext', words.join(', '));
  }

  function under(event) {
    const box = svg.getBoundingClientRect();
    const x = (event.clientX - box.left) * width / box.width;
    let best = 0;
    read.x.forEach(function (px, i) {
      if (Math.abs(px - x) < Math.abs(read.x[best] - x)) {
        best = i;
      }
    });
    show(best, (event.clientY - box.top) * height / box.height);
  }

  svg.addEventListener('pointerdown', function (event) {
    if (marked && marked.figure !== figure) {
      marked.clear();
    }
    under(event);
  });
  svg.addEventListener('pointermove', function (event) {
    if (event.pointerType === 'mouse' || event.buttons) {
      under(event);
    }
  });
  svg.addEventListener('pointerleave', function (event) {
    if (event.pointerType === 'mouse') {
      clear();
    }
  });
  figure.addEventListener('keydown', function (event) {
    const last = read.x.length - 1;
    const from = at < 0 ? last : at;
    const to = { ArrowLeft: from - 1, ArrowRight: from + 1, Home: 0, End: last }[event.key];
    if (event.key === 'Escape') {
      clear();
    } else if (to !== undefined) {
      event.preventDefault();
      show(Math.max(0, Math.min(last, to)), null);
    }
  });
}

function setUpCharts(root) {
  root.querySelectorAll('figure[data-read]').forEach(setUpChart);
}
setUpCharts(document);
document.addEventListener('pointerdown', function (event) {
  if (marked && !marked.figure.contains(event.target)) {
    marked.clear();
  }
});

// An open page keeps its figures current: it asks for itself again and puts
// the new parts (data-live) in place of the old, so nothing you are reading
// moves and nothing you are typing is lost. When the page has changed shape,
// such as after a halt, it loads whole instead.
const REFRESH_EVERY = 60 * 1000;
let asking = 0;

function liveIds(root) {
  return Array.from(root.querySelectorAll('[data-live]')).map(function (el) { return el.id; }).sort().join(' ');
}

function stateOf(root) {
  const el = root.querySelector('[data-state]');
  return el ? el.dataset.state : '';
}

function typing() {
  return Array.from(document.querySelectorAll('main input:not([type=hidden]), main textarea, main select')).some(function (el) {
    return el === document.activeElement || (el.type === 'checkbox' ? el.checked !== el.defaultChecked :
      el.tagName !== 'SELECT' && el.value !== el.defaultValue);
  });
}

// swap puts part b's content where a is, keeping what you had opened open.
function swap(a, b) {
  const open = Array.from(a.querySelectorAll('details')).map(function (el) { return el.open; });
  b.querySelectorAll('details').forEach(function (el, i) { el.open = Boolean(open[i]); });
  const fresh = document.importNode(b, true);
  const focused = a.contains(document.activeElement) && document.activeElement.getAttribute('href');
  a.replaceWith(fresh);
  if (focused) {
    const again = Array.from(fresh.querySelectorAll('a')).find(function (el) { return el.getAttribute('href') === focused; });
    if (again) {
      again.focus({ preventScroll: true });
    }
  }
  setUpCharts(fresh);
}

function refresh(href) {
  const mine = ++asking;
  return fetch(href, { headers: { Accept: 'text/html' } }).then(function (response) {
    if (!response.ok) {
      throw new Error('not refreshed');
    }
    return response.text();
  }).then(function (text) {
    if (mine !== asking) {
      return; // a later tap has asked for something else
    }
    const page = new DOMParser().parseFromString(text, 'text/html');
    if (liveIds(page) !== liveIds(document) || stateOf(page) !== stateOf(document)) {
      if (!typing()) {
        window.location.replace(href);
      }
      return;
    }
    if (marked) {
      marked.clear();
    }
    page.querySelectorAll('[data-live]').forEach(function (part) {
      swap(document.getElementById(part.id), part);
    });
    const views = page.querySelector('.views');
    if (views) {
      document.querySelector('.views').replaceWith(document.importNode(views, true));
    }
  });
}

if (document.querySelector('[data-live]')) {
  let last = Date.now();
  const again = function () {
    if (document.visibilityState !== 'visible' || marked) {
      return;
    }
    last = Date.now();
    refresh(window.location.pathname + window.location.search).catch(function () {
      // Offline, or the NAS is away: the figures stay, with the time they are from.
    });
  };
  window.setInterval(again, REFRESH_EVERY);
  const back = function () {
    if (Date.now() - last > 5000) {
      again();
    }
  };
  document.addEventListener('visibilitychange', back);
  window.addEventListener('pageshow', function (event) {
    if (event.persisted) {
      last = 0;
      back();
    }
  });
}

// A range opens in place, and the next chart you see opens on it too.
document.addEventListener('click', function (event) {
  const link = event.target.closest('.chart-ranges a');
  if (!link || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
    return;
  }
  const key = new URLSearchParams(link.search).get('range') || '';
  if (/^[0-9a-z]{1,4}$/.test(key)) {
    document.cookie = 'range=' + key + '; path=/; max-age=31536000; SameSite=Strict' +
      (window.location.protocol === 'https:' ? '; Secure' : '');
  }
  event.preventDefault();
  link.closest('ul').querySelectorAll('a').forEach(function (el) { el.removeAttribute('aria-current'); });
  link.setAttribute('aria-current', 'true');
  const href = link.pathname + link.search;
  refresh(href).then(function () {
    history.replaceState(history.state, '', href);
  }).catch(function () {
    window.location.assign(href);
  });
});

// base64url text to bytes, for the VAPID public key.
function fromBase64Url(text) {
  const padded = text.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((text.length + 3) % 4);
  const raw = atob(padded);
  const bytes = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) {
    bytes[i] = raw.charCodeAt(i);
  }
  return bytes;
}

// bytes to base64url text without padding, for the subscription's keys.
function toBase64Url(buffer) {
  const bytes = new Uint8Array(buffer);
  let raw = '';
  for (let i = 0; i < bytes.length; i++) {
    raw += String.fromCharCode(bytes[i]);
  }
  return btoa(raw).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function sameBytes(a, b) {
  if (!a || !b) {
    return false;
  }
  const x = new Uint8Array(a);
  const y = new Uint8Array(b);
  return x.length === y.length && x.every(function (v, i) { return v === y[i]; });
}

// subscribe returns this device's push subscription for key, replacing one
// made with an older key.
function subscribe(registration, key) {
  return registration.pushManager.getSubscription().then(function (existing) {
    if (existing && sameBytes(existing.options.applicationServerKey, key)) {
      return existing;
    }
    const fresh = function () {
      return registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
    };
    return existing ? existing.unsubscribe().then(fresh) : fresh();
  });
}

(function setUpNotifications() {
  const form = document.getElementById('push-subscribe');
  if (!form) {
    return;
  }
  const status = document.getElementById('push-status');
  const say = function (text) {
    if (status) {
      status.textContent = text;
    }
  };
  if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) {
    say('This browser cannot show notifications here. On iPhone, add sherwood to your home screen and open it from there.');
    form.querySelector('button').disabled = true;
    return;
  }
  let busy = false;
  form.addEventListener('submit', function (event) {
    event.preventDefault();
    if (busy) {
      return;
    }
    busy = true;
    say('Asking the phone for permission…');
    // The permission request must start inside the tap, so it comes first.
    Notification.requestPermission()
      .then(function (permission) {
        if (permission !== 'granted') {
          throw new Error('blocked');
        }
        return navigator.serviceWorker.ready;
      })
      .then(function (registration) {
        return subscribe(registration, fromBase64Url(form.dataset.key));
      })
      .then(function (subscription) {
        form.elements.endpoint.value = subscription.endpoint;
        form.elements.p256dh.value = toBase64Url(subscription.getKey('p256dh'));
        form.elements.auth.value = toBase64Url(subscription.getKey('auth'));
        say('Saving…');
        form.submit();
      })
      .catch(function (err) {
        busy = false;
        say(err && err.message === 'blocked'
          ? 'Notifications are blocked for sherwood. Allow them in the phone\'s settings, then try again.'
          : 'Notifications could not be turned on. Try again.');
      });
  });
})();
