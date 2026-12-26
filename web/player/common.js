// For both pages: the api, and the terminal of a session.

// The access token stays in memory. A page that has none, or an old one, gets it with the refresh cookie.
let token;

// refresh runs in one tab at a time: each one uses up the cookie and sets the next.
const refresh = () => navigator.locks.request('refresh', async () => {
  const r = await fetch('/api/v1/auth/refresh', {method: 'POST'});
  if (!r.ok) return token = null;
  const s = await r.json();
  token = s.access_token;
  return s;
});
let ready = refresh();

async function call(method, path, body) {
  await ready;
  const send = () => fetch('/api/v1' + path, {
    method,
    headers: {...(token && {Authorization: 'Bearer ' + token}), ...(body && {'Content-Type': 'application/json'})},
    body: body && JSON.stringify(body),
  });
  let r = await send();
  if (r.status === 401 && token) { // it lives 15 min
    const old = token;
    token = null; // calls made at the same time wait for this refresh too
    ready = refresh();
    if (await ready && token !== old) r = await send();
  }
  const out = r.status === 204 ? null : await r.json();
  if (!r.ok) throw Object.assign(new Error(out.error), {status: r.status, body: out});
  return out;
}

// attach opens the terminal; every attempt needs a fresh ticket. own: we may type.
async function attach(id, query = '') {
  const {ticket, mode} = await call('POST', `/sessions/${id}/ticket`);
  const ws = new WebSocket(`${location.origin.replace('http', 'ws')}/api/v1/sessions/${id}/terminal?ticket=${ticket}${query}`);
  ws.binaryType = 'arraybuffer';
  return {ws, own: mode === 'rw'};
}

// el makes an element; kids are elements or text, never HTML.
const el = (tag, props = {}, ...kids) => {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...kids);
  return e;
};
