// Sherwood's only page script. It keeps the way back. It registers the service worker, which keeps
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
