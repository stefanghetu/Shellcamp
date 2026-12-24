// For both pages: the api, and the terminal of a session.

// shortcut: no token, api runs with -dev-user; add the Authorization header here once auth lands.
async function call(method, path) {
  const r = await fetch('/api/v1' + path, {method});
  const body = r.status === 204 ? null : await r.json();
  if (!r.ok) throw Object.assign(new Error(body.error), {status: r.status, body});
  return body;
}

// attach opens the terminal; every attempt needs a fresh ticket. own: we may type.
async function attach(id, query = '') {
  const {ticket, mode} = await call('POST', `/sessions/${id}/ticket`);
  const ws = new WebSocket(`${location.origin.replace('http', 'ws')}/api/v1/sessions/${id}/terminal?ticket=${ticket}${query}`);
  ws.binaryType = 'arraybuffer';
  return {ws, own: mode === 'rw'};
}
