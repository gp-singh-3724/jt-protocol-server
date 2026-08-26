// Operator console.
//
// Plain ES modules, no framework, no build step. Everything below runs from the
// binary that serves it.
//
// The one external dependency is the basemap, loaded lazily and only for the
// fleet map. If it fails — no internet, a blocked CDN, an air-gapped site — the
// map falls back to a plain canvas plot and everything else keeps working.

const api = {
  async get(path) {
    const r = await fetch(path, { headers: { accept: 'application/json' } });
    if (!r.ok) throw new Error(`${r.status} ${await r.text()}`);
    return r.json();
  },
  async post(path, body) {
    const r = await fetch(path, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await r.text();
    let data = {};
    try { data = text ? JSON.parse(text) : {}; } catch { data = { error: text }; }
    return { status: r.status, data };
  },
  async del(path) {
    const r = await fetch(path, { method: 'DELETE' });
    return r.status;
  },
};

const state = {
  devices: new Map(),   // imei -> fleet entry
  selected: null,
  filter: '',
  map: null,
  maplibre: null,
  driver: null,
  markers: new Map(),
  tapping: false,
  pc: null,
  videoStages: [],
};

const $ = (id) => document.getElementById(id);

// ── Chrome ────────────────────────────────────────────────────────────

$('tabs').addEventListener('click', (e) => {
  const btn = e.target.closest('.tab');
  if (!btn) return;
  showView(btn.dataset.view);
});

function showView(name) {
  for (const t of document.querySelectorAll('.tab')) {
    t.classList.toggle('is-active', t.dataset.view === name);
  }
  for (const v of document.querySelectorAll('.view')) {
    v.classList.toggle('is-active', v.id === `view-${name}`);
  }
  if (name === 'alarms') loadAlarms();
  if (name === 'health') loadHealth();
  if (name === 'fleet' && state.map) setTimeout(() => state.map.resize(), 50);
}

$('subtabs').addEventListener('click', (e) => {
  const btn = e.target.closest('.subtab');
  if (!btn) return;
  for (const t of document.querySelectorAll('.subtab')) {
    t.classList.toggle('is-active', t === btn);
  }
  for (const p of document.querySelectorAll('.panel')) {
    p.classList.toggle('is-active', p.id === `panel-${btn.dataset.panel}`);
  }
  if (btn.dataset.panel === 'commands') loadCommandHistory();
});

let toastTimer;
function toast(msg, isError = false) {
  const el = $('toast');
  el.textContent = msg;
  el.classList.toggle('is-error', isError);
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.hidden = true; }, 4000);
}

// ── Fleet ─────────────────────────────────────────────────────────────

async function loadFleet() {
  try {
    const data = await api.get('/api/v1/fleet?limit=5000');
    state.devices.clear();
    for (const d of data.devices || []) state.devices.set(d.device, d);
    renderFleet();
  } catch (err) {
    toast(`Fleet unavailable: ${err.message}`, true);
  }
}

function renderFleet() {
  const list = $('device-list');
  const filter = state.filter.toLowerCase();
  const entries = [...state.devices.values()].filter((d) =>
    !filter || d.device.includes(filter) || (d.plate || '').toLowerCase().includes(filter));

  // Online first, then by identity, so the vehicles somebody can act on are
  // at the top rather than scattered through a list of parked ones.
  entries.sort((a, b) => (b.online - a.online) || a.device.localeCompare(b.device));

  $('count-total').textContent = state.devices.size;
  $('count-online').textContent = [...state.devices.values()].filter((d) => d.online).length;

  list.replaceChildren(...entries.map((d) => {
    const li = document.createElement('li');
    li.className = d.device === state.selected ? 'is-selected' : '';
    li.dataset.imei = d.device;

    const dot = document.createElement('span');
    dot.className = `dot ${d.online ? 'is-live' : ''}`;
    const imei = document.createElement('span');
    imei.className = 'imei';
    imei.textContent = d.device;
    const plate = document.createElement('span');
    plate.className = 'plate';
    plate.textContent = d.plate || d.variant || '';

    li.append(dot, imei, plate);
    return li;
  }));

  drawMarkers();
}

$('device-list').addEventListener('click', (e) => {
  const li = e.target.closest('li');
  if (li) selectDevice(li.dataset.imei);
});

$('fleet-filter').addEventListener('input', (e) => {
  state.filter = e.target.value.trim();
  renderFleet();
});

// ── Map, with a graceful fallback ─────────────────────────────────────

async function initMap() {
  try {
    // Loaded lazily so a blocked CDN costs a fallback rather than a blank page.
    const [{ default: maplibre }] = await Promise.all([
      import('https://unpkg.com/maplibre-gl@4.7.1/dist/maplibre-gl.js?module'),
      loadCSS('https://unpkg.com/maplibre-gl@4.7.1/dist/maplibre-gl.css'),
    ]);
    state.maplibre = maplibre;
    state.map = new maplibre.Map({
      container: 'map',
      style: 'https://demotiles.maplibre.org/style.json',
      center: [77.209, 28.6139],
      zoom: 9,
      attributionControl: true,
    });
    state.map.on('load', drawMarkers);
  } catch {
    // No basemap. Plot on a canvas instead: less pretty, entirely local, and
    // still answers "where is everything".
    $('map').hidden = true;
    $('map-fallback').hidden = false;
    $('plot').hidden = false;
    window.addEventListener('resize', drawPlot);
    drawPlot();
  }
}

function loadCSS(href) {
  return new Promise((resolve, reject) => {
    const link = document.createElement('link');
    link.rel = 'stylesheet';
    link.href = href;
    link.onload = resolve;
    link.onerror = reject;
    document.head.append(link);
  });
}

function drawMarkers() {
  if (!state.map || !state.maplibre || !state.map.loaded()) { drawPlot(); return; }

  const seen = new Set();
  for (const d of state.devices.values()) {
    if (!d.lat && !d.lon) continue;
    seen.add(d.device);

    let marker = state.markers.get(d.device);
    if (!marker) {
      const el = document.createElement('div');
      el.style.cssText =
        'width:11px;height:11px;border-radius:50%;border:2px solid #0d1117;cursor:pointer';
      el.title = `${d.device} ${d.plate || ''}`;
      el.addEventListener('click', () => selectDevice(d.device));
      marker = new state.maplibre.Marker({ element: el }).setLngLat([d.lon, d.lat]).addTo(state.map);
      state.markers.set(d.device, marker);
    } else {
      marker.setLngLat([d.lon, d.lat]);
    }

    const el = marker.getElement();
    el.style.background = d.online ? '#3fb950' : '#8b98a9';
    el.style.outline = d.device === state.selected ? '2px solid #3d8bfd' : 'none';
  }

  // Markers for devices that vanished from the fleet listing are removed, so a
  // long-running console does not accumulate them.
  for (const [imei, marker] of state.markers) {
    if (!seen.has(imei)) {
      marker.remove();
      state.markers.delete(imei);
    }
  }
}

// drawPlot renders vehicles on a plain canvas. It is the fallback when there is
// no basemap, and it also runs alongside one as a cheap always-available view.
function drawPlot() {
  const canvas = $('plot');
  if (canvas.hidden) return;

  const rect = canvas.parentElement.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  canvas.width = rect.width * dpr;
  canvas.height = rect.height * dpr;

  const ctx = canvas.getContext('2d');
  ctx.scale(dpr, dpr);
  ctx.clearRect(0, 0, rect.width, rect.height);

  const points = [...state.devices.values()].filter((d) => d.lat || d.lon);
  if (points.length === 0) {
    ctx.fillStyle = '#8b98a9';
    ctx.font = '13px system-ui';
    ctx.fillText('No positions yet.', 20, 30);
    return;
  }

  const lats = points.map((p) => p.lat);
  const lons = points.map((p) => p.lon);
  const pad = 0.02;
  const minLat = Math.min(...lats) - pad, maxLat = Math.max(...lats) + pad;
  const minLon = Math.min(...lons) - pad, maxLon = Math.max(...lons) + pad;

  const x = (lon) => ((lon - minLon) / (maxLon - minLon || 1)) * (rect.width - 40) + 20;
  // Latitude increases northward, canvas y increases downward.
  const y = (lat) => rect.height - 20 - ((lat - minLat) / (maxLat - minLat || 1)) * (rect.height - 40);

  ctx.strokeStyle = '#1a212b';
  ctx.lineWidth = 1;
  for (let i = 0; i <= 8; i++) {
    const gx = 20 + (i / 8) * (rect.width - 40);
    const gy = 20 + (i / 8) * (rect.height - 40);
    ctx.beginPath(); ctx.moveTo(gx, 20); ctx.lineTo(gx, rect.height - 20); ctx.stroke();
    ctx.beginPath(); ctx.moveTo(20, gy); ctx.lineTo(rect.width - 20, gy); ctx.stroke();
  }

  for (const p of points) {
    ctx.beginPath();
    ctx.arc(x(p.lon), y(p.lat), p.device === state.selected ? 7 : 4.5, 0, Math.PI * 2);
    ctx.fillStyle = p.online ? '#3fb950' : '#8b98a9';
    ctx.fill();
    if (p.device === state.selected) {
      ctx.strokeStyle = '#3d8bfd';
      ctx.lineWidth = 2;
      ctx.stroke();
    }
  }
}

$('plot').addEventListener('click', (e) => {
  // Nearest vehicle within a reasonable radius, so clicking roughly at a dot
  // selects it.
  const rect = e.target.getBoundingClientRect();
  const cx = e.clientX - rect.left, cy = e.clientY - rect.top;
  let best = null, bestDist = 400;
  for (const d of state.devices.values()) {
    if (!d.lat && !d.lon) continue;
    const el = markerScreenPos(d, rect);
    if (!el) continue;
    const dist = (el.x - cx) ** 2 + (el.y - cy) ** 2;
    if (dist < bestDist) { bestDist = dist; best = d.device; }
  }
  if (best) selectDevice(best);
});

function markerScreenPos(d, rect) {
  const points = [...state.devices.values()].filter((p) => p.lat || p.lon);
  if (!points.length) return null;
  const lats = points.map((p) => p.lat), lons = points.map((p) => p.lon);
  const pad = 0.02;
  const minLat = Math.min(...lats) - pad, maxLat = Math.max(...lats) + pad;
  const minLon = Math.min(...lons) - pad, maxLon = Math.max(...lons) + pad;
  return {
    x: ((d.lon - minLon) / (maxLon - minLon || 1)) * (rect.width - 40) + 20,
    y: rect.height - 20 - ((d.lat - minLat) / (maxLat - minLat || 1)) * (rect.height - 40),
  };
}

// ── Device detail ─────────────────────────────────────────────────────

async function selectDevice(imei) {
  state.selected = imei;
  renderFleet();
  showView('device');

  $('device-title').textContent = imei;
  $('device-subtitle').textContent = 'Loading…';

  try {
    const d = await api.get(`/api/v1/devices/${imei}`);
    const live = state.devices.get(imei) || {};
    $('device-subtitle').textContent = [d.plate, d.variant, d.firmware].filter(Boolean).join(' · ') || '—';

    const badges = [
      { text: live.online ? 'online' : 'offline', cls: live.online ? 'is-ok' : 'is-off' },
      { text: d.profile, cls: '' },
    ];
    // Live view needs a recorded twelve-digit media identifier. Showing this
    // beats offering a button that can only fail.
    badges.push(d.media_ready
      ? { text: 'media ready', cls: 'is-ok' }
      : { text: 'no 1078 id — live view unavailable', cls: 'is-warn' });
    if (d.disabled) badges.push({ text: 'disabled', cls: 'is-warn' });

    $('device-badges').replaceChildren(...badges.map((b) => {
      const s = document.createElement('span');
      s.className = `badge ${b.cls}`;
      s.textContent = b.text;
      return s;
    }));

    await loadDriver();
    renderOverview(d, live);
    $('video-start').disabled = !d.media_ready;
  } catch (err) {
    $('device-subtitle').textContent = err.message;
  }
}

// loadDriver fetches who was most recently at the wheel.
//
// Failure is not surfaced: a fleet without driver cards has no driver history
// and that is not an error, it is the ordinary case for the front-only variant.
async function loadDriver() {
  state.driver = null;
  try {
    const data = await api.get(`/api/v1/devices/${state.selected}/drivers?limit=1`);
    if (data.drivers && data.drivers.length > 0) state.driver = data.drivers[0];
  } catch {
    // Nothing to show, which is different from something being wrong.
  }
}

function renderOverview(d, live) {
  const cards = [
    ['Last position', live.lat ? `${live.lat.toFixed(5)}, ${live.lon.toFixed(5)}` : '—', true],
    ['Speed', live.speed_kph !== undefined ? `${live.speed_kph.toFixed(1)} km/h` : '—'],
    ['Heading', live.heading !== undefined ? `${live.heading}°` : '—'],
    ['Last seen', live.last_seen ? new Date(live.last_seen).toLocaleString() : 'never'],
    ['Gateway', live.gateway_id || '—', true],
    ['Wire identifier', d.wire_id, true],
    ['1078 identifier', d.sim_1078 || 'not recorded', true],
    ['SIM number', d.msisdn || '—', true],
    // Everything below is what the device says about itself, and stays empty
    // until something asks it. "Request device info" is the command that fills
    // these in, and saying so beats showing three dashes with no explanation.
    ['Firmware', d.firmware || 'ask the device', true],
    ['Hardware', d.hardware || 'ask the device', true],
    ['SIM ICCID', d.iccid || 'ask the device', true],
    ['Driver', state.driver ? `${state.driver.name} (${state.driver.state})` : '—'],
  ];
  $('overview-cards').replaceChildren(...cards.map(([k, v, mono]) => {
    const el = document.createElement('div');
    el.className = 'card';
    const kk = document.createElement('div'); kk.className = 'k'; kk.textContent = k;
    const vv = document.createElement('div'); vv.className = `v${mono ? ' mono' : ''}`; vv.textContent = v;
    el.append(kk, vv);
    return el;
  }));
}

// ── Wire tap ──────────────────────────────────────────────────────────

$('tap-start').addEventListener('click', async () => {
  if (!state.selected) return toast('Select a device first', true);
  const { status, data } = await api.post(`/api/v1/devices/${state.selected}/tap`);
  if (status !== 200) return toast(data.error || 'Tap refused', true);

  state.tapping = true;
  $('tap-start').disabled = true;
  $('tap-stop').disabled = false;
  $('tap-note').textContent = `Tapping until ${new Date(data.until).toLocaleTimeString()}.`;
  $('wire-tape').replaceChildren();
  toast('Wire tap started');
});

$('tap-stop').addEventListener('click', async () => {
  if (!state.selected) return;
  await api.del(`/api/v1/devices/${state.selected}/tap`);
  state.tapping = false;
  $('tap-start').disabled = false;
  $('tap-stop').disabled = true;
  $('tap-note').textContent = 'Tap stopped.';
});

function appendFrame(ev) {
  const tape = $('wire-tape');
  tape.querySelector('.empty')?.remove();

  const row = document.createElement('div');
  row.className = 'frame';

  const dir = document.createElement('div');
  dir.className = `dir ${ev.inbound ? 'is-in' : 'is-out'}`;
  dir.textContent = `${ev.inbound ? '▼ in ' : '▲ out'} ${new Date(ev.at).toLocaleTimeString()}`;

  const hex = document.createElement('div');
  hex.className = 'hex';
  hex.textContent = ev.hex || '';

  const decoded = document.createElement('div');
  decoded.className = 'decoded';
  decoded.textContent = ev.decoded || ev.msg_id || '';
  if (ev.warning) {
    const w = document.createElement('div');
    w.className = 'warn';
    w.textContent = `⚠ ${ev.warning}`;
    decoded.append(w);
  }

  row.append(dir, hex, decoded);
  tape.prepend(row);

  // Bounded: a tap left running for minutes must not grow the DOM without
  // limit and make the tab unusable.
  while (tape.childElementCount > 300) tape.lastElementChild.remove();
}

// ── Commands ──────────────────────────────────────────────────────────

// The catalogue comes from the API rather than being restated here.
//
// It was restated here, and it drifted: twelve commands in this file against
// thirty-two the platform accepted, with nothing able to notice. What the
// platform will build is the only defensible source for what a form should
// offer.
let COMMANDS = [];

async function loadCommandCatalogue() {
  let data;
  try {
    data = await api.get('/api/v1/commands');
  } catch (err) {
    // The command panel is useless without the catalogue, so it says so and
    // disables itself rather than offering an empty menu that fails on submit.
    $('cmd-type').replaceChildren(new Option('commands unavailable', ''));
    $('cmd-send').disabled = true;
    $('cmd-dry').disabled = true;
    toast(`Command catalogue unavailable: ${err.message}`, true);
    return;
  }
  COMMANDS = data.commands || [];

  // Grouped, because thirty-two commands in one flat list is a scroll rather
  // than a menu.
  const groups = new Map();
  for (const c of COMMANDS) {
    if (!groups.has(c.group)) groups.set(c.group, []);
    groups.get(c.group).push(c);
  }

  $('cmd-type').replaceChildren(...[...groups].map(([name, cmds]) => {
    const g = document.createElement('optgroup');
    g.label = name;
    g.append(...cmds.map((c) => {
      const o = document.createElement('option');
      o.value = c.id;
      o.textContent = c.destructive ? `${c.label} — destructive` : c.label;
      return o;
    }));
    return g;
  }));
  renderCommandArgs();
}

function renderCommandArgs() {
  const cmd = COMMANDS.find((c) => c.id === $('cmd-type').value);
  if (!cmd) return;

  $('cmd-args').replaceChildren(...(cmd.args || []).map((a) => {
    const label = document.createElement('label');
    label.textContent = a.name.replace(/_/g, ' ');
    if (a.help) label.title = a.help;

    const input = document.createElement('input');
    // The API's types map onto three inputs. "time" is a datetime-local so a
    // window can be picked rather than typed as RFC 3339 by hand.
    input.type = { number: 'number', bool: 'checkbox', time: 'datetime-local' }[a.type] || 'text';
    if (a.type === 'bool') {
      input.checked = a.default === true;
    } else if (a.default !== undefined && a.default !== null) {
      input.value = a.default;
    }
    if (a.required) {
      input.required = true;
      input.placeholder = 'required';
    }
    input.dataset.arg = a.name;
    input.dataset.type = a.type;
    label.append(input);
    return label;
  }));
  $('cmd-preview').hidden = true;
}

$('cmd-type').addEventListener('change', renderCommandArgs);
loadCommandCatalogue();

function collectArgs() {
  const args = {};
  for (const input of $('cmd-args').querySelectorAll('input')) {
    const name = input.dataset.arg;
    switch (input.dataset.type) {
      case 'number':
        args[name] = Number(input.value);
        break;
      case 'bool':
        args[name] = input.checked;
        break;
      case 'time':
        // An empty window means "use the server's default", which is an hour
        // ending now — sending an empty string instead would be a parse error.
        if (input.value) args[name] = new Date(input.value).toISOString();
        break;
      default:
        if (input.value !== '') args[name] = input.value;
    }
  }
  return args;
}

$('cmd-dry').addEventListener('click', async () => {
  if (!state.selected) return toast('Select a device first', true);
  const { status, data } = await api.post(`/api/v1/devices/${state.selected}/commands`, {
    type: $('cmd-type').value, args: collectArgs(), dry_run: true,
  });
  const pre = $('cmd-preview');
  pre.hidden = false;
  pre.textContent = status === 200
    ? `${data.msg_id}   ${data.bytes} bytes${data.destructive ? '   ⚠ destructive' : ''}\n\n${data.hex}`
    : `Error: ${data.error}`;
});

$('cmd-send').addEventListener('click', async () => {
  if (!state.selected) return toast('Select a device first', true);
  const cmd = COMMANDS.find((c) => c.id === $('cmd-type').value);
  const args = collectArgs();

  if (cmd.destructive) {
    // Show the exact bytes alongside the warning, so the decision is made
    // against the thing that would be sent rather than a description of it.
    const preview = await api.post(`/api/v1/devices/${state.selected}/commands`, {
      type: cmd.id, args, dry_run: true,
    });
    const ok = await confirmDialog(
      cmd.label,
      `This cannot be undone, and the device may not be able to acknowledge it. Send to ${state.selected}?`,
      preview.data.hex);
    if (!ok) return;
  }

  const { status, data } = await api.post(`/api/v1/devices/${state.selected}/commands`, {
    type: cmd.id, args, confirm: cmd.destructive === true,
  });
  if (status === 202 || status === 200) {
    toast(`Sent — ${data.command_id}`);
    loadCommandHistory();
  } else {
    toast(data.error || `Failed (${status})`, true);
  }
});

async function loadCommandHistory() {
  if (!state.selected) return;
  try {
    const data = await api.get(`/api/v1/devices/${state.selected}/commands?limit=50`);
    const body = $('cmd-history').querySelector('tbody');
    body.replaceChildren(...(data.commands || []).map((c) => {
      const tr = document.createElement('tr');
      for (const text of [
        new Date(c.issued_at).toLocaleString(),
        c.msg_id + (c.destructive ? '  ⚠' : ''),
        c.state + (c.error ? ` — ${c.error}` : ''),
        c.source,
      ]) {
        const td = document.createElement('td');
        td.textContent = text;
        tr.append(td);
      }
      return tr;
    }));
  } catch (err) {
    toast(err.message, true);
  }
}

function confirmDialog(title, body, hex) {
  return new Promise((resolve) => {
    const dlg = $('confirm');
    $('confirm-title').textContent = title;
    $('confirm-body').textContent = body;
    const pre = $('confirm-hex');
    pre.hidden = !hex;
    pre.textContent = hex || '';

    const done = (v) => {
      dlg.close();
      $('confirm-ok').removeEventListener('click', ok);
      $('confirm-cancel').removeEventListener('click', cancel);
      resolve(v);
    };
    const ok = () => done(true);
    const cancel = () => done(false);

    $('confirm-ok').addEventListener('click', ok);
    $('confirm-cancel').addEventListener('click', cancel);
    dlg.showModal();
  });
}

// ── Video ─────────────────────────────────────────────────────────────

const VIDEO_STAGES = ['command acknowledged', 'device connected', 'first packet', 'key frame', 'playing'];

function resetStages() {
  state.videoStages = VIDEO_STAGES.map((name) => ({ name, at: null, failed: false }));
  renderStages();
}

function markStage(index, failed = false) {
  const s = state.videoStages[index];
  if (!s || s.at) return;
  s.at = performance.now();
  s.failed = failed;
  renderStages();
}

function renderStages() {
  const start = state.videoStages[0]?.at;
  $('video-stages').replaceChildren(...state.videoStages.map((s) => {
    const el = document.createElement('div');
    el.className = `stage${s.at ? (s.failed ? ' is-failed' : ' is-done') : ''}`;
    const n = document.createElement('span'); n.textContent = s.name;
    const t = document.createElement('span'); t.className = 't';
    t.textContent = s.at && start ? `${Math.round(s.at - start)} ms` : '';
    el.append(n, t);
    return el;
  }));
}

$('video-start').addEventListener('click', async () => {
  if (!state.selected) return toast('Select a device first', true);
  resetStages();

  const channel = Number($('video-channel').value);
  const mainStream = $('video-main').checked;

  // Tell the device where to connect first; the relay address comes back from
  // the API, which knows which relay serves this device's region.
  const started = await api.post(`/api/v1/devices/${state.selected}/commands`, {
    type: 'live-view',
    args: { channel, relay_address: location.hostname, main_stream: mainStream },
  });
  if (started.status !== 202 && started.status !== 200) {
    markStage(0, true);
    return toast(started.data.error || 'Could not start the stream', true);
  }
  markStage(0);

  try {
    const pc = new RTCPeerConnection();
    state.pc = pc;
    pc.addTransceiver('video', { direction: 'recvonly' });

    pc.ontrack = (e) => {
      markStage(2);
      $('video').srcObject = e.streams[0];
      $('video').onplaying = () => { markStage(3); markStage(4); };
    };

    const offer = await pc.createOffer();
    await pc.setLocalDescription(offer);
    await new Promise((resolve) => {
      if (pc.iceGatheringState === 'complete') return resolve();
      pc.addEventListener('icegatheringstatechange', () => {
        if (pc.iceGatheringState === 'complete') resolve();
      });
      setTimeout(resolve, 3000);
    });

    const r = await fetch(`/whep/${state.selected}/${channel}`, {
      method: 'POST',
      headers: { 'content-type': 'application/sdp' },
      body: pc.localDescription.sdp,
    });
    if (!r.ok) {
      markStage(1, true);
      throw new Error(`relay refused: ${r.status} ${await r.text()}`);
    }
    markStage(1);

    await pc.setRemoteDescription({ type: 'answer', sdp: await r.text() });
    $('video-start').disabled = true;
    $('video-stop').disabled = false;
  } catch (err) {
    toast(err.message, true);
    stopVideo();
  }
});

$('video-stop').addEventListener('click', stopVideo);

function stopVideo() {
  if (state.pc) { state.pc.close(); state.pc = null; }
  $('video').srcObject = null;
  $('video-start').disabled = false;
  $('video-stop').disabled = true;
  if (state.selected) {
    api.post(`/api/v1/devices/${state.selected}/commands`, {
      type: 'stop-live-view', args: { channel: Number($('video-channel').value) },
    }).catch(() => {});
  }
}

// ── History ───────────────────────────────────────────────────────────

$('history-load').addEventListener('click', async () => {
  if (!state.selected) return toast('Select a device first', true);
  const hours = Number($('history-window').value);
  const to = new Date();
  const from = new Date(to.getTime() - hours * 3600e3);

  try {
    const data = await api.get(
      `/api/v1/devices/${state.selected}/track` +
      `?from=${from.toISOString()}&to=${to.toISOString()}&limit=5000`);

    $('history-note').textContent = data.truncated
      ? `${data.count} points (truncated — narrow the window for the full track)`
      : `${data.count} points`;

    const body = $('history-table').querySelector('tbody');
    body.replaceChildren(...(data.points || []).slice(-500).reverse().map((p) => {
      const tr = document.createElement('tr');
      for (const text of [
        new Date(p.at).toLocaleString(),
        p.lat.toFixed(5), p.lon.toFixed(5),
        `${p.speed_kph.toFixed(1)} km/h`, `${p.heading}°`,
        p.positioned ? 'yes' : 'no',
      ]) {
        const td = document.createElement('td');
        td.textContent = text;
        tr.append(td);
      }
      return tr;
    }));
  } catch (err) {
    toast(err.message, true);
  }
});

// ── Alarms ────────────────────────────────────────────────────────────

const SEVERE = new Set(['collision', 'rollover', 'emergency', 'fatigue', 'vehicle-stolen', 'illegal-movement']);

async function loadAlarms() {
  try {
    const open = $('alarms-open').checked;
    const data = await api.get(`/api/v1/alarms?open=${open}&limit=200`);
    const feed = $('alarm-feed');

    if (!data.alarms || data.alarms.length === 0) {
      const li = document.createElement('li');
      li.textContent = open ? 'Nothing outstanding.' : 'No alarms recorded.';
      feed.replaceChildren(li);
      return;
    }

    feed.replaceChildren(...data.alarms.map((a) => {
      const li = document.createElement('li');
      li.className = [SEVERE.has(a.kind) ? 'is-severe' : '', a.acknowledged ? 'is-acked' : ''].join(' ').trim();

      const kind = document.createElement('span'); kind.className = 'kind'; kind.textContent = a.kind;
      const imei = document.createElement('span'); imei.className = 'imei'; imei.textContent = a.device;
      const when = document.createElement('span'); when.className = 'when';
      when.textContent = new Date(a.ingested_at).toLocaleString();

      li.append(kind, imei);
      if (!a.acknowledged) {
        const btn = document.createElement('button');
        btn.className = 'btn btn-quiet';
        btn.textContent = 'Acknowledge';
        btn.addEventListener('click', async (e) => {
          e.stopPropagation();
          await api.post(`/api/v1/alarms/${a.id}/ack`, { note: '' });
          loadAlarms();
        });
        li.append(btn);
      }
      li.append(when);
      li.addEventListener('click', () => selectDevice(a.device));
      return li;
    }));
  } catch (err) {
    toast(err.message, true);
  }
}

$('alarms-refresh').addEventListener('click', loadAlarms);
$('alarms-open').addEventListener('change', loadAlarms);

// ── Health ────────────────────────────────────────────────────────────

async function loadHealth() {
  try {
    const s = await api.get('/api/v1/fleet/stats?since=1h');
    const cards = [
      ['Provisioned', s.provisioned ?? '—'],
      ['Online', s.online ?? '—'],
      ['Devices reporting (1h)', s.devices_reporting ?? '—'],
      ['Positions (1h)', (s.positions ?? 0).toLocaleString()],
      ['Alarms (1h)', s.alarms ?? '—'],
      ['Console subscribers', s.subscribers ?? 0],
    ];
    $('health-cards').replaceChildren(...cards.map(([k, v]) => {
      const el = document.createElement('div');
      el.className = 'card';
      const kk = document.createElement('div'); kk.className = 'k'; kk.textContent = k;
      const vv = document.createElement('div'); vv.className = 'v'; vv.textContent = v;
      el.append(kk, vv);
      return el;
    }));

    // Modelled figures come from the capacity model. Seeing them beside the
    // real ones daily is what stops the model quietly rotting.
    const rate = (s.positions ?? 0) / 3600;
    const rows = [
      ['Inbound message rate', '13,300 /s at 100k devices', `${rate.toFixed(1)} /s`],
      ['Devices', '100,000', String(s.provisioned ?? 0)],
      ['Positions per day', '864,000,000', ((s.positions ?? 0) * 24).toLocaleString()],
    ];
    $('model-table').querySelector('tbody').replaceChildren(...rows.map((r) => {
      const tr = document.createElement('tr');
      for (const text of r) {
        const td = document.createElement('td');
        td.textContent = text;
        tr.append(td);
      }
      return tr;
    }));
  } catch (err) {
    toast(err.message, true);
  }
}

// ── Live event stream ─────────────────────────────────────────────────

function connectStream() {
  const es = new EventSource('/api/v1/stream');

  es.onopen = () => {
    $('stream-dot').className = 'dot is-live';
    $('stream-label').textContent = 'live';
  };

  es.onerror = () => {
    $('stream-dot').className = 'dot is-down';
    $('stream-label').textContent = 'reconnecting';
    // EventSource reconnects on its own, which is most of why it was chosen
    // over a WebSocket for a one-directional feed.
  };

  const handle = (kind) => (e) => {
    let payload;
    try { payload = JSON.parse(e.data); } catch { return; }
    const data = payload.data ?? payload;

    if (kind === 'position') {
      const existing = state.devices.get(data.device);
      if (existing) {
        Object.assign(existing, {
          lat: data.lat, lon: data.lon, speed_kph: data.speed_kph,
          heading: data.heading, online: true, last_seen: payload.at,
        });
        renderFleet();
      }
    } else if (kind === 'alarm') {
      if (document.querySelector('#view-alarms.is-active')) loadAlarms();
      toast(`${data.kind || 'alarm'} — ${data.device}`, SEVERE.has(data.kind));
    } else if (kind === 'frame') {
      if (state.tapping && data.device === state.selected) appendFrame(data);
    } else if (kind === 'device') {
      loadFleet();
    }
  };

  for (const kind of ['position', 'alarm', 'frame', 'device']) {
    es.addEventListener(kind, handle(kind));
  }
}

// ── Start ─────────────────────────────────────────────────────────────

resetStages();
loadFleet();
initMap();
connectStream();

// A periodic refresh as a backstop. The stream carries live updates; this
// catches anything missed while a tab was backgrounded or the stream was down.
setInterval(loadFleet, 30_000);
