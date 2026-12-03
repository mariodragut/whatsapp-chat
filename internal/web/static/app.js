// Dashboard and WhatsApp simulator. Vanilla JS, no dependencies.
(function () {
  'use strict';

  // ---------- helpers ----------

  function el(tag, attrs) {
    var node = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (k) {
        var v = attrs[k];
        if (v === undefined || v === null || v === false) return;
        if (k === 'class') node.className = v;
        else if (k.slice(0, 2) === 'on') node.addEventListener(k.slice(2), v);
        else node.setAttribute(k, v === true ? '' : v);
      });
    }
    for (var i = 2; i < arguments.length; i++) append(node, arguments[i]);
    return node;
  }

  function append(node, kid) {
    if (kid === undefined || kid === null || kid === false) return;
    if (Array.isArray(kid)) { kid.forEach(function (k) { append(node, k); }); return; }
    node.appendChild(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }

  function normPhone(p) {
    return String(p || '').replace(/[\s+\-()]/g, '').replace(/^00/, '');
  }

  function pad(n) { return n < 10 ? '0' + n : String(n); }

  function clock(iso, secs) {
    var d = new Date(iso);
    if (isNaN(d)) return '';
    return pad(d.getHours()) + ':' + pad(d.getMinutes()) + (secs ? ':' + pad(d.getSeconds()) : '');
  }

  function fullDate(iso) {
    var d = new Date(iso);
    return isNaN(d) ? '' : d.toLocaleString();
  }

  function ago(iso, nowMs) {
    var t = new Date(iso).getTime();
    if (isNaN(t)) return '';
    var s = Math.max(0, Math.round(((nowMs || Date.now()) - t) / 1000));
    if (s < 60) return s + 's ago';
    var m = Math.floor(s / 60);
    if (m < 60) return m + 'm ago';
    var h = Math.floor(m / 60);
    if (h < 48) return h + 'h ' + pad(m % 60) + 'm ago';
    return Math.floor(h / 24) + 'd ago';
  }

  function getJSON(url) {
    return fetch(url, { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
      if (!r.ok) throw new Error(url + ': HTTP ' + r.status);
      return r.json();
    });
  }

  function postJSON(url, body) {
    return fetch(url, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body)
    }).then(function (r) {
      if (!r.ok) {
        return r.text().then(function (t) { throw new Error((t || 'HTTP ' + r.status).trim()); });
      }
      return r;
    });
  }

  function setLive(state, text) {
    var dot = document.getElementById('live-dot');
    var label = document.getElementById('live-text');
    if (dot) dot.className = 'dot ' + (state === true ? 'live' : state === false ? 'down' : '');
    if (label) label.textContent = text;
  }

  var toastTimer;
  function toast(msg) {
    var t = document.getElementById('toast');
    if (!t) return;
    t.textContent = msg;
    t.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { t.classList.remove('show'); }, 3000);
  }

  var ROLE = { site_manager: 'Site manager', accountant: 'Accountant' };
  var STATE = {
    reserved: ['Reserved', 'info'],
    awaiting_approval: ['Awaiting approval', 'warn'],
    approved: ['Approved', 'ok'],
    rejected: ['Rejected', 'bad']
  };

  function pill(text, cls) { return el('span', { class: 'pill ' + (cls || '') }, text); }

  function windowLabel(u, nowMs) {
    if (u.windowOpen) return 'Window open · ' + ago(u.lastInbound, nowMs);
    if (u.lastInbound) return 'Window closed · ' + ago(u.lastInbound, nowMs);
    return 'Window closed · no inbound yet';
  }

  // ---------- dashboard ----------

  function table(cols, rows, emptyText) {
    if (!rows.length) return el('div', { class: 'empty' }, emptyText);
    return el('table', null,
      el('thead', null, el('tr', null, cols.map(function (c) {
        return el('th', { class: c.cls }, c.label);
      }))),
      el('tbody', null, rows.map(function (r) {
        return el('tr', null, cols.map(function (c) {
          return el('td', { class: c.cls }, c.render(r));
        }));
      }))
    );
  }

  function person(name, phone) {
    if (!phone) return '—';
    return [name || ('+' + phone), name ? el('span', { class: 'sub mono' }, '+' + phone) : null];
  }

  function fill(id, count, node) {
    var box = document.getElementById('t-' + id);
    box.replaceChildren(node);
    document.getElementById('n-' + id).textContent = count;
  }

  function renderDashboard(s) {
    var now = new Date(s.now).getTime() || Date.now();
    document.getElementById('nav-sim').hidden = !s.simEnabled;

    fill('requests', s.requests.length, table([
      { label: 'ID', cls: 'num', render: function (r) { return '#' + r.id; } },
      { label: 'Requester', render: function (r) { return person(r.requesterName, r.requester); } },
      { label: 'Item', render: function (r) { return r.item; } },
      { label: 'Qty', cls: 'num', render: function (r) { return r.qty; } },
      { label: 'In stock', cls: 'num', render: function (r) { return r.inStock; } },
      { label: 'To buy', cls: 'num', render: function (r) { return r.toBuy; } },
      { label: 'Site', render: function (r) { return r.site || '—'; } },
      { label: 'State', render: function (r) {
        var st = STATE[r.state] || [r.state, ''];
        return pill(st[0], st[1]);
      } },
      { label: 'Decided by', render: function (r) { return person(r.decidedByName, r.decidedBy); } },
      { label: 'Updated', render: function (r) {
        return el('span', { title: fullDate(r.updatedAt) }, ago(r.updatedAt, now));
      } }
    ], s.requests, 'No requests yet. Send one from the simulator.'));

    fill('users', s.users.length, table([
      { label: 'Name', render: function (u) { return [u.name, u.site ? el('span', { class: 'sub' }, u.site) : null]; } },
      { label: 'Role', render: function (u) { return ROLE[u.role] || u.role; } },
      { label: 'Phone', render: function (u) { return el('span', { class: 'mono' }, '+' + u.phone); } },
      { label: 'Channel', render: function (u) { return pill(u.channel, u.channel === 'whatsapp' ? 'ok' : 'info'); } },
      { label: 'Last inbound', render: function (u) {
        return u.lastInbound ? el('span', { title: fullDate(u.lastInbound) }, ago(u.lastInbound, now)) : 'never';
      } },
      { label: 'Window', render: function (u) { return pill(u.windowOpen ? 'Open' : 'Closed', u.windowOpen ? 'ok' : 'bad'); } }
    ], s.users, 'No users in the directory.'));

    fill('stock', s.stock.length, table([
      { label: 'Item', render: function (x) { return x.item; } },
      { label: 'Available', cls: 'num', render: function (x) { return x.qty; } },
      { label: 'Status', render: function (x) {
        if (x.qty <= 0) return pill('Out of stock', 'bad');
        if (x.qty < 10) return pill('Low', 'warn');
        return pill('In stock', 'ok');
      } }
    ], s.stock, 'No stock data (external stock service).'));

    fill('queue', s.queue.length, table([
      { label: 'ID', cls: 'num', render: function (q) { return q.id; } },
      { label: 'To', render: function (q) { return person(q.toName, q.to); } },
      { label: 'Kind', render: function (q) { return pill(q.kind); } },
      { label: 'Text', cls: 'wrap', render: function (q) { return q.text; } },
      { label: 'Queued', render: function (q) { return el('span', { title: fullDate(q.createdAt) }, ago(q.createdAt, now)); } }
    ], s.queue, 'Queue is empty. Messages wait here while a 24h window is closed.'));

    var KIND = { sent: 'ok', flush: 'ok', template: 'info', queued: 'warn', ping: 'info', age: 'warn' };
    fill('events', s.events.length, table([
      { label: 'Time', render: function (e) { return el('span', { class: 'mono', title: fullDate(e.at) }, clock(e.at, true)); } },
      { label: 'Kind', render: function (e) { return pill(e.kind, KIND[e.kind]); } },
      { label: 'Detail', cls: 'wrap', render: function (e) { return el('span', { class: 'mono' }, e.detail); } }
    ], s.events, 'No events yet.'));
  }

  function startDashboard() {
    function tick() {
      getJSON('/api/state').then(function (s) {
        renderDashboard(s);
        setLive(true, 'Live · updated ' + clock(new Date().toISOString(), true));
      }).catch(function () {
        setLive(false, 'Offline · retrying');
      }).then(function () { setTimeout(tick, 2000); });
    }
    tick();
  }

  // ---------- simulator ----------

  var panes = {};        // normalized phone -> pane
  var unknownPane = null;
  var seen = {};         // seq -> true
  var buttonTitles = {}; // button id -> title, for showing taps nicely

  function initials(name) {
    return String(name || '?').split(/\s+/).filter(Boolean).slice(0, 2).map(function (w) {
      return w[0].toUpperCase();
    }).join('') || '?';
  }

  function send(pane, body) {
    var from = pane.phone();
    if (!from) { toast('Enter a phone number first'); return Promise.resolve(); }
    body.from = from;
    return postJSON('/sim/api/send', body).catch(function (e) { toast('Send failed: ' + e.message); });
  }

  function makePane(user) {
    var unknown = !user;
    var pane = { unknown: unknown, user: user };
    var phoneInput = unknown ? el('input', { type: 'tel', value: '+40799999999', placeholder: 'Phone number', 'aria-label': 'Phone number' }) : null;
    pane.phone = function () { return unknown ? normPhone(phoneInput.value) : user.phone; };

    var badge = pill(unknown ? 'Not in directory' : '…');
    pane.badge = badge;

    var ageBtn = el('button', { class: 'btn', type: 'button', title: 'Move the last inbound message 25h into the past, closing the 24h window',
      onclick: function () {
        var phone = pane.phone();
        if (!phone) { toast('Enter a phone number first'); return; }
        ageBtn.disabled = true;
        postJSON('/api/age', { phone: phone, hours: 25 }).then(function () {
          toast('Window for +' + phone + ' closed (last inbound moved 25h back)');
          return refreshState();
        }).catch(function (e) { toast('Failed: ' + e.message); })
          .then(function () { ageBtn.disabled = false; });
      } }, '⏩ +25h');

    var hintText = unknown ? 'Messages from numbers that are not in the directory appear here.' : 'No messages yet. Say hello to the bot.';
    pane.msgs = el('div', { class: 'msgs' });
    pane.clear = function () { pane.msgs.replaceChildren(el('div', { class: 'hint' }, hintText)); };
    pane.clear();

    var input = el('input', { type: 'text', placeholder: 'Type a message', 'aria-label': 'Message' });
    var form = el('form', { class: 'composer', onsubmit: function (ev) {
      ev.preventDefault();
      var text = input.value.trim();
      if (!text) return;
      input.value = '';
      pane.stick = true;
      send(pane, { text: text });
    } }, input, el('button', { class: 'btn primary', type: 'submit' }, 'Send'));

    var who = unknown
      ? el('div', { class: 'who' }, el('div', { class: 'name' }, 'Unknown number'), phoneInput)
      : el('div', { class: 'who' },
          el('div', { class: 'name' }, user.name),
          el('div', { class: 'meta' }, (ROLE[user.role] || user.role) + (user.site ? ' · ' + user.site : '') + ' · +' + user.phone));

    pane.root = el('section', { class: 'pane' },
      el('div', { class: 'pane-head' }, el('div', { class: 'avatar' }, unknown ? '?' : initials(user.name)), who),
      el('div', { class: 'pane-bar' }, badge, el('span', { class: 'spacer' }), ageBtn),
      pane.msgs,
      form);
    return pane;
  }

  function nearBottom(box) { return box.scrollHeight - box.scrollTop - box.clientHeight < 60; }

  function renderEntry(e) {
    if (!e || seen[e.seq]) return;
    seen[e.seq] = true;
    var phone = normPhone(e.phone);
    var pane = panes[phone] || unknownPane;
    if (!pane) return;
    var m = e.msg || {};
    var dir = e.dir === 'in' ? 'in' : 'out';
    var bubble = el('div', { class: 'bubble ' + dir, 'data-seq': e.seq });

    if (pane.unknown) bubble.appendChild(el('span', { class: 'from' }, '+' + phone));

    if (dir === 'in' && e.in && e.in.Kind === 'button') {
      bubble.classList.add('tap');
      append(bubble, '↪ ' + (buttonTitles[e.in.ButtonID] || e.in.ButtonID));
    } else if (m.Kind === 'template' && m.Template) {
      append(bubble, '[template ' + m.Template.Name + '] ' + (m.Template.Params || []).join(' | '));
    } else {
      append(bubble, m.Text || '');
    }

    if (dir === 'out' && m.Buttons && m.Buttons.length) {
      bubble.appendChild(el('div', { class: 'chips' }, m.Buttons.map(function (b) {
        buttonTitles[b.ID] = b.Title;
        return el('button', { class: 'chip', type: 'button', title: b.ID, onclick: function () {
          pane.stick = true;
          send(pane, { button_id: b.ID });
        } }, b.Title || b.ID);
      })));
    }
    bubble.appendChild(el('span', { class: 'time', title: fullDate(e.at) }, clock(e.at)));

    var box = pane.msgs;
    var stick = pane.stick || nearBottom(box);
    var hint = box.querySelector('.hint');
    if (hint) hint.remove();
    // Insert in seq order (history and live events may interleave).
    var after = null;
    for (var n = box.lastElementChild; n; n = n.previousElementSibling) {
      if (Number(n.getAttribute('data-seq')) < e.seq) { after = n; break; }
    }
    box.insertBefore(bubble, after ? after.nextSibling : box.firstChild);
    if (stick) { box.scrollTop = box.scrollHeight; pane.stick = false; }
  }

  function loadHistory() {
    return getJSON('/sim/api/history').then(function (list) {
      (list || []).forEach(renderEntry);
    });
  }

  // rebuild clears every pane and re-renders from the server's history. The
  // hub's seq restarts with the server, so a reconnect must not trust `seen`.
  // Clearing happens before the fetch: live events that arrive meanwhile are
  // rendered once and then skipped by the history pass.
  function rebuild() {
    seen = {};
    Object.keys(panes).forEach(function (k) { panes[k].clear(); });
    if (unknownPane) unknownPane.clear();
    return loadHistory();
  }

  var simState = null;
  function updateBadges() {
    if (!simState) return;
    var now = new Date(simState.now).getTime() || Date.now();
    simState.users.forEach(function (u) {
      var p = panes[u.phone];
      if (!p) return;
      p.badge.textContent = windowLabel(u, now);
      p.badge.className = 'pill ' + (u.windowOpen ? 'ok' : 'bad');
    });
  }

  function refreshState() {
    return getJSON('/api/state').then(function (s) { simState = s; updateBadges(); });
  }

  function connect() {
    var es = new EventSource('/sim/api/events');
    es.onopen = function () {
      setLive(true, 'Live');
      // Rebuild from scratch: covers the gap since the last load and a
      // server restart (seq numbers start over).
      rebuild().catch(function () {});
    };
    es.onmessage = function (ev) {
      try { renderEntry(JSON.parse(ev.data)); } catch (err) { /* ignore malformed */ }
    };
    es.onerror = function () { setLive(false, 'Reconnecting…'); };
  }

  function startSim() {
    var host = document.getElementById('panes');
    getJSON('/api/state').then(function (s) {
      simState = s;
      s.users.filter(function (u) { return u.sim; }).forEach(function (u) {
        var p = makePane(u);
        panes[u.phone] = p;
        host.appendChild(p.root);
      });
      unknownPane = makePane(null);
      host.appendChild(unknownPane.root);
      updateBadges();
      return loadHistory();
    }).then(function () {
      connect();
      setInterval(function () { refreshState().catch(function () {}); }, 3000);
    }).catch(function (e) {
      setLive(false, 'Failed to load');
      host.appendChild(el('div', { class: 'card empty' }, 'Could not load the simulator: ' + e.message));
    });
  }

  if (document.body.getAttribute('data-page') === 'sim') startSim();
  else startDashboard();
})();
