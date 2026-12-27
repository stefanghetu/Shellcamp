// The part after # picks the view. call, el and md are in /common.js.
const $ = id => document.getElementById(id);
let me = null; // null is a guest

const get = path => call('GET', path);
const link = (href, text, className = '') => el('a', {href, className}, text);
const dim = text => el('p', {className: 'dim'}, text);
const date = s => new Date(s).toLocaleDateString(undefined, {dateStyle: 'medium'});
const localNow = () => new Date(Date.now() - new Date().getTimezoneOffset() * 6e4).toISOString().slice(0, 16);
const count = (n, one) => `${n} ${one}${n === 1 ? '' : 's'}`;

let toastTimer;
function toast(text) {
  $('toast').textContent = text;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $('toast').textContent = '', 5000);
}

// button is disabled while f runs, errors go to the toast
function button(text, f, props = {}) {
  const b = el('button', {type: 'button', ...props}, text);
  b.onclick = async () => {
    b.disabled = true;
    try { await f(); } catch (e) { toast(e.message); }
    b.disabled = false;
  };
  return b;
}

// act is a button that reloads the page after f
const act = (text, f) => button(text, async () => { await f(); await show(); });

const field = (label, input) => el('label', {}, el('span', {}, label), input);
const select = (props, options) => {
  const s = el('select', {}, ...options.map(([value, text]) => el('option', {value}, text)));
  return Object.assign(s, props); // the value only sticks once the options are there
};

const newPassword = (name, label) => field(label, el('input', {name, type: 'password', autocomplete: 'new-password', required: true,
  minLength: 8, pattern: '(?=.*\\p{L})(?=.*\\p{Nd}).*', title: 'at least a letter and a digit'}));

// form calls submit with the values by name
function form(props, submitText, submit, ...kids) {
  const err = el('p', {className: 'bad', role: 'alert'});
  const b = el('button', {className: 'main'}, submitText);
  const f = el('form', props, ...kids, err, b);
  f.onsubmit = async e => {
    e.preventDefault();
    b.disabled = true;
    err.textContent = '';
    try { await submit(Object.fromEntries(new FormData(f))); } catch (e) { err.textContent = e.message; }
    b.disabled = false;
  };
  return f;
}

// edit is a button that opens the fields over the page
const edit = (title, save, ...fields) => button('Edit', () => {
  const d = el('dialog', {}, el('h2', {}, title), form({}, 'Save', async v => { await save(v); d.close(); await show(); }, ...fields),
    el('p'), button('Cancel', () => d.close()));
  d.onclose = () => d.remove();
  document.body.append(d);
  d.showModal();
});

function table(head, rows) {
  return el('div', {className: 'scroll'}, el('table', {},
    el('thead', {}, el('tr', {}, ...head.map(h => el('th', {}, h)))),
    el('tbody', {}, ...rows.map(r => el('tr', {}, ...r.map(c => el('td', {}, c ?? '')))))));
}

// pages fills list, a page at a time
async function pages(path, list, empty, draw) {
  const more = button('Show more', () => load());
  let cursor;
  async function load() {
    const p = await get(path + (path.includes('?') ? '&' : '?') + (cursor ? 'cursor=' + cursor : ''));
    list.append(...p.items.map(draw));
    if (!cursor && !p.items.length) list.append(dim(empty));
    cursor = p.next_cursor;
    more.hidden = !cursor;
  }
  await load();
  return el('p', {style: 'margin-top: 16px'}, more);
}

const labCard = l => el('a', {className: 'card', href: '#/labs/' + l.id},
  el('h3', {}, l.title), el('p', {}, l.summary),
  el('div', {className: 'meta'}, el('span', {}, l.category_name), el('span', {}, l.difficulty), el('span', {}, `${l.estimated_minutes} min`), l.starts_count ? el('span', {}, count(l.starts_count, 'start')) : '',
    l.status === 'published' ? '' : el('span', {className: 'bad'}, l.status)));

const difficulties = ['beginner', 'intermediate', 'advanced'].map(d => [d, d]);

// each view gets the id and the query of the url
// approve has what an admin answers to an author who asked to publish
const approve = l => el('span', {className: 'row'}, ...[['Approve', 'published'], ['Refuse', 'draft']].map(([text, status]) =>
  act(text, () => call('PATCH', '/admin/labs/' + l.id, {status}))));

const views = {
  async home() {
    const l = await get('/landing');
    return [
      el('section', {className: 'hero'},
        el('h1', {}, 'Learn Linux in a real terminal'),
        el('p', {}, 'Pick a lab and get your own machine in under a second. Follow the steps, and every one is checked on the spot.'),
        el('div', {className: 'row'}, link('#/labs', 'Browse the labs', 'main'), me ? '' : link('#/register', 'Create an account')),
        el('div', {className: 'term', ariaHidden: true}, '~# sleep 1000 &\n[1] 42\n~# kill -STOP $!\n', el('span', {className: 'ok'}, '✓ Pause: passed')),
        el('p', {className: 'meta'}, `${count(l.labs, 'lab')}, ${count(l.users, 'user')}, ${count(l.steps_done, 'step')} solved so far, ${count(l.live_sessions, 'terminal')} open now`)),
      el('h2', {}, 'Popular labs'),
      el('div', {className: 'grid'}, ...l.popular_labs.map(labCard)),
      el('h2', {}, 'New labs'),
      el('div', {className: 'grid'}, ...l.newest_labs.map(labCard)),
      el('h2', {}, 'Categories'),
      el('div', {className: 'row'}, ...l.categories.map(c => link('#/labs?category=' + c.slug, `${c.name} (${c.labs})`))),
    ];
  },

  async labs(_, q) {
    const {items: categories} = await get('/categories');
    const list = el('div', {className: 'grid'});
    // the filters are in the url, to share a search
    const f = el('form', {className: 'row'},
      el('input', {name: 'q', type: 'search', placeholder: 'Search labs', ariaLabel: 'Search labs', maxLength: 60, value: q.get('q') ?? ''}),
      select({name: 'category', ariaLabel: 'Category', value: q.get('category') ?? ''},
        [['', 'all categories'], ...categories.map(c => [c.slug, `${c.name} (${c.labs})`])]),
      select({name: 'difficulty', ariaLabel: 'Difficulty', value: q.get('difficulty') ?? ''}, [['', 'any difficulty'], ...difficulties]),
      select({name: 'minutes', ariaLabel: 'Length', value: q.get('minutes') ?? ''}, [['', 'any length'], ...[15, 30, 60].map(m => [m, `up to ${m} min`])]),
      select({name: 'sort', ariaLabel: 'Sort', value: q.get('sort') ?? 'newest'},
        [['newest', 'newest first'], ['oldest', 'oldest first'], ['title', 'by title'], ['shortest', 'shortest first'], ['longest', 'longest first'], ['popular', 'most popular']]));
    const go = () => location.hash = '#/labs?' + new URLSearchParams([...new FormData(f)].filter(([, v]) => v));
    f.onchange = go;
    f.onsubmit = e => { e.preventDefault(); go(); };
    const more = await pages('/labs?' + q, list, 'No lab matches.', labCard);
    return [el('div', {className: 'row'}, el('h1', {}, 'Labs'), me ? el('span', {className: 'push'}, link('#/edit', 'Write a lab')) : ''),
      f, el('p'), list, more];
  },

  async lab(id) {
    const l = await get('/labs/' + id);
    return [
      el('h1', {}, l.title),
      el('p', {className: 'meta'}, l.category_name, el('span', {}, l.difficulty), el('span', {}, `about ${l.estimated_minutes} min`),
        l.author ? el('span', {}, 'by ', link('#/users/' + l.author, l.author)) : '', l.status === 'published' ? '' : el('span', {className: 'bad'}, l.locked ? 'archived by an admin' : l.status === 'pending' ? 'waiting for an admin to approve it' : l.status)),
      md(l.description || l.summary),
      el('div', {className: 'row'},
        !me ? link('#/login?next=' + encodeURIComponent('/#/labs/' + l.id), 'Log in to start', 'main')
          : l.status !== 'archived' && l.steps.length ? link('/play?lab=' + l.id, 'Start the lab', 'main') : '',
        l.can_edit ? link('#/edit/' + l.id, 'Edit') : '',
        l.status === 'pending' ? (me.role === 'admin' ? approve(l) : '')
          : l.can_edit && l.status !== 'published' && (!l.locked || me.role === 'admin')
            ? act(l.status === 'draft' && me.role !== 'admin' ? 'Ask to publish' : 'Publish', () => call('POST', `/labs/${l.id}/publish`)) : '',
        l.can_edit && l.status === 'published' ? act('Archive', () => call('POST', `/labs/${l.id}/archive`)) : '',
        l.can_edit && ['draft', 'pending'].includes(l.status) ? button('Delete', async () => {
          if (!confirm('Delete this lab?')) return;
          await call('DELETE', '/labs/' + l.id);
          location.hash = '#/mylabs';
        }) : ''),
      el('h2', {}, 'Steps'),
      el('ol', {className: 'steps'}, ...l.steps.map(s => el('li', {className: s.completed ? 'done' : ''}, s.title))),
    ];
  },

  async mylabs() {
    const list = el('div', {className: 'grid'});
    const more = await pages('/me/labs', list, 'You have no labs yet.', labCard);
    return [el('div', {className: 'row'}, el('h1', {}, 'My labs'), el('span', {className: 'push'}, link('#/edit', 'Write a lab', 'main'))), list, more];
  },

  async edit(id) {
    const [{items: categories}, {items: images}, l] = await Promise.all([get('/categories'), get('/images'),
      id ? get('/labs/' + id) : {slug: '', title: '', summary: '', description: '', difficulty: 'beginner', estimated_minutes: 15, steps: []}]);
    if (id && !l.can_edit) throw new Error('Only its author can change this lab.');
    const steps = el('div');
    steps.append(...l.steps.map(stepEditor));
    const title = el('input', {name: 'title', value: l.title, required: true, maxLength: 120});
    const slug = el('input', {name: 'slug', value: l.slug, required: true, pattern: '[a-z0-9\\-]{3,60}', title: '3 to 60 lowercase letters, digits or -'});
    if (!id) title.oninput = () => slug.value = title.value.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '').slice(0, 60);
    if (id && !images.some(i => i.id === l.image_id)) images.push({id: l.image_id, slug: 'the current image', version: 'not ready anymore'});
    return [el('h1', {}, id ? 'Edit lab' : 'New lab'),
      form({}, 'Save', async v => {
        const saved = await call(id ? 'PUT' : 'POST', id ? '/labs/' + id : '/labs', {
          slug: v.slug, title: v.title, summary: v.summary, description: v.description, category: v.category, difficulty: v.difficulty,
          image_id: +v.image_id, estimated_minutes: +v.estimated_minutes, steps: [...steps.children].map(s => s.read()),
        });
        toast('Saved.');
        location.hash = '#/labs/' + saved.id;
      },
        el('div', {className: 'cols'}, field('Title', title), field('Slug, the short name', slug)),
        field('Summary, shown in the catalog', el('input', {name: 'summary', value: l.summary, maxLength: 300})),
        field('Description: `code`, **bold**, lists and ``` blocks work', el('textarea', {name: 'description', value: l.description, rows: 6})),
        el('div', {className: 'cols'},
          field('Category', select({name: 'category', value: l.category_slug ?? categories[0]?.slug}, categories.map(c => [c.slug, c.name]))),
          field('Image', select({name: 'image_id', value: l.image_id ?? images[0]?.id}, images.map(i => [i.id, `${i.slug}:${i.version}`]))),
          field('Difficulty', select({name: 'difficulty', value: l.difficulty}, difficulties)),
          field('Minutes', el('input', {name: 'estimated_minutes', type: 'number', min: 1, max: 600, required: true, value: l.estimated_minutes}))),
        el('h2', {}, 'Steps'), steps,
        el('p', {}, button('Add a step', () => steps.append(stepEditor({title: '', instructions: '', hint: ''})))))];
  },

  async user(name) {
    const u = await get('/users/' + encodeURIComponent(name));
    return profile(u, u.visibility === 'private' && !u.created_at ? 'This profile is private.' : 'No labs started yet.');
  },

  async me() {
    const u = await get('/me');
    return [...profile(u, 'No labs started yet. Pick one from the catalog.'),
      el('h2', {}, 'Settings'),
      form({className: 'narrow'}, 'Save', async v => {
        await call('PATCH', '/me', v);
        toast('Saved.');
        await show();
      },
        field('Email', el('input', {name: 'email', type: 'email', value: u.email, required: true})),
        field('Current password, only to change the email', el('input', {name: 'password', type: 'password', autocomplete: 'current-password'})),
        field('Display name', el('input', {name: 'display_name', value: u.display_name, maxLength: 60})),
        field('About you', el('textarea', {name: 'bio', value: u.bio, maxLength: 1000})),
        field('Avatar, an https link', el('input', {name: 'avatar_url', type: 'url', value: u.avatar_url ?? ''})),
        field('Who sees your profile', select({name: 'visibility', value: u.visibility}, [['public', 'everyone'], ['private', 'only you and the teachers of your classes']]))),
      el('h2', {}, 'Password'),
      form({className: 'narrow'}, 'Change password', async v => {
        await call('PUT', '/me/password', v);
        // this device was logged out too
        await logIn('/auth/login', {login: u.username, password: v.new});
        toast('Password changed, other devices were logged out.');
        await show();
      },
        field('Current password', el('input', {name: 'old', type: 'password', autocomplete: 'current-password', required: true})),
        newPassword('new', 'New password, with a letter and a digit')),
      ...(u.role === 'admin' ? [] : [el('h2', {}, 'Delete account'),
        dim('Your progress goes with it. The labs you wrote stay, without your name. Delete your classes first.'),
        form({className: 'narrow'}, 'Delete my account', async v => {
          if (!confirm('Delete your account for good?')) return;
          await call('DELETE', '/me', v);
          token = null; // logout only clears the cookie
          await call('POST', '/auth/logout');
          location.href = '/';
        }, field('Your password', el('input', {name: 'password', type: 'password', autocomplete: 'current-password', required: true})))])];
  },

  async classes() {
    const {items} = await get('/me/classrooms');
    return [el('h1', {}, 'Classes'),
      items.length ? el('div', {className: 'grid'}, ...items.map(c => el('a', {className: 'card', href: '#/classes/' + c.id},
        el('h3', {}, c.name), el('p', {}, c.description),
        el('div', {className: 'meta'}, el('span', {}, c.role === 'pending' ? 'waiting to be accepted' : c.role), el('span', {}, count(c.students, 'student'))))))
        : dim('You are not in a class yet.'),
      el('div', {className: 'cols'},
        el('section', {}, el('h2', {}, 'Join a class'),
          form({}, 'Join', async v => location.hash = '#/classes/' + (await call('POST', '/classrooms/join', v)).id,
            field('Code from your teacher', el('input', {name: 'code', required: true, autocomplete: 'off'})))),
        el('section', {}, el('h2', {}, 'Start a class'),
          form({}, 'Create', async v => location.hash = '#/classes/' + (await call('POST', '/classrooms', v)).id, ...classFields({name: '', description: '', join_mode: 'open'}))))];
  },

  async class(id) {
    const c = await get('/classrooms/' + id);
    const base = '/classrooms/' + id;
    const head = [el('h1', {}, c.name), dim(`by ${c.owner}`), md(c.description)];
    if (c.role === 'pending') return [...head, el('p', {}, 'A teacher has to accept you first.')];
    const labs = c.labs ?? [], members = c.members ?? [];
    const teaches = c.role === 'owner' || c.role === 'teacher';
    const leave = () => button('Leave the class', async () => {
      if (!confirm('Leave this class?')) return;
      await call('DELETE', `${base}/members/${me.id}`);
      location.hash = '#/classes';
    });
    const out = [...head, el('h2', {}, 'Labs'),
      labs.length ? table(['Lab', 'Due', teaches ? 'Finished' : 'Your steps', ''], labs.map(l => [
        l.status === 'published' ? link('#/labs/' + l.lab_id, l.title) : `${l.title} (${l.status})`, l.due_at ? date(l.due_at) : '',
        teaches ? `${l.finished} of ${c.students}` : `${l.done} of ${l.steps}`,
        teaches ? act('Remove', () => call('DELETE', `${base}/labs/${l.lab_id}`)) : '']))
        : dim('No labs yet.')];
    if (!teaches) return [...out, el('p'), leave()];

    const found = el('datalist', {id: 'found'}), ids = new Map();
    const search = el('input', {name: 'lab', required: true, autocomplete: 'off', placeholder: 'type its title'});
    search.setAttribute('list', 'found');
    search.oninput = async () => {
      if (ids.has(search.value)) return;
      const {items} = await get('/labs?limit=10&q=' + encodeURIComponent(search.value));
      for (const l of items) ids.set(l.title, l.id);
      found.replaceChildren(...items.map(l => el('option', {value: l.title})));
    };
    const {items: scores} = await get(base + '/scores');
    const done = new Map(scores.map(s => [s.user_id + ' ' + s.lab_id, s.done]));
    const students = members.filter(m => m.role === 'student' && m.status === 'accepted');
    return [...out,
      el('h3', {style: 'margin-top: 20px'}, 'Give a lab'),
      form({className: 'narrow'}, 'Give', async v => {
        if (!ids.has(v.lab)) throw new Error('Pick a lab from the list.');
        await call('PUT', `${base}/labs/${ids.get(v.lab)}`, {due_at: v.due ? new Date(v.due).toISOString() : null});
        await show();
      }, field('Lab', search), found, field('Due, optional', el('input', {name: 'due', type: 'datetime-local', min: localNow()}))),

      el('h2', {}, 'Progress'),
      students.length && labs.length ? table(['Student', ...labs.map(l => l.title)], students.map(m => [link('#/users/' + m.username, m.username),
        ...labs.map(l => {
          const n = done.get(m.user_id + ' ' + l.lab_id) ?? 0;
          return el('span', {className: n && n === l.steps ? 'ok' : n ? '' : 'dim'}, `${n}/${l.steps}`);
        })])) : dim('It shows up once there are students and labs.'),
      el('p', {}, link('/live', 'Watch their terminals live')),

      el('h2', {}, 'Members'),
      el('div', {className: 'row'}, 'Join code: ', el('code', {}, c.join_code), act('New code', () => call('POST', base + '/code')),
        el('span', {className: 'dim'}, c.join_mode === 'open' ? 'Anyone with the code gets in.' : 'You accept everyone who asks.')),
      members.length ? table(['User', 'Role', ''], members.map(m => {
        const change = body => call('PATCH', `${base}/members/${m.user_id}`, body);
        return [link('#/users/' + m.username, m.username), m.status === 'pending' ? 'asks to join' : m.role, el('div', {className: 'row'},
          m.status === 'pending' ? act('Accept', () => change({accept: true})) : '',
          m.status === 'accepted' && c.role === 'owner' ? act(m.role === 'student' ? 'Make teacher' : 'Make student', () => change({role: m.role === 'student' ? 'teacher' : 'student'})) : '',
          m.role === 'student' || c.role === 'owner' ? act(m.status === 'pending' ? 'Refuse' : 'Remove', () => call('DELETE', `${base}/members/${m.user_id}`)) : '')];
      })) : '',
      ...(c.role === 'owner' ? [el('h2', {}, 'Settings'),
        form({className: 'narrow'}, 'Save', async v => { await call('PUT', base, v); toast('Saved.'); await show(); }, ...classFields(c)),
        el('p'), button('Delete the class', async () => {
          if (!confirm('Delete this class, with its members and labs?')) return;
          await call('DELETE', base);
          location.hash = '#/classes';
        })] : [el('p'), leave()]),
    ];
  },

  async admin(tab = 'users', q) {
    const tabs = el('p', {className: 'row'}, ...['users', 'labs', 'classes', 'images', 'categories', 'audit'].map(t => {
      const a = link('#/admin/' + t, t);
      if (t === tab) a.ariaCurrent = 'page';
      return a;
    }), link('/live', 'live sessions'));
    const set = (text, path, body) => act(text, () => call('PATCH', path, body));
    const del = (path, name) => act('Delete', () => confirm(`Delete ${name} for good?`) && call('DELETE', path));
    const search = () => {
      const i = el('input', {name: 'q', type: 'search', placeholder: 'Search', ariaLabel: 'Search', value: q.get('q') ?? ''});
      return el('form', {onsubmit: e => { e.preventDefault(); location.hash = `#/admin/${tab}?q=` + encodeURIComponent(i.value); }}, i);
    };
    // a table that grows as pages load
    const list = async (path, head, draw) => {
      const t = table(head, []);
      const more = await pages(path, t.querySelector('tbody'), 'Nothing here.', x => el('tr', {}, ...draw(x).map(c => el('td', {}, c ?? ''))));
      return [t, more];
    };
    const query = new URLSearchParams({q: q.get('q') ?? '', status: q.get('status') ?? ''});
    const body = {
      users: async () => [search(), ...await list('/admin/users?' + query, ['User', 'Email', 'Since', 'Role', ''], u => [
        link('#/users/' + u.username, u.username), u.email, date(u.created_at), u.banned_at ? el('span', {className: 'bad'}, 'banned') : u.role,
        u.id === me.id ? '' : el('div', {className: 'row'},
          edit(u.username, v => call('PATCH', '/admin/users/' + u.id, v),
            field('Name', el('input', {name: 'display_name', value: u.display_name, maxLength: 60})),
            field('Email', el('input', {name: 'email', type: 'email', value: u.email, required: true}))),
          set(u.role === 'admin' ? 'Make member' : 'Make admin', '/admin/users/' + u.id, {role: u.role === 'admin' ? 'member' : 'admin'}),
          set(u.banned_at ? 'Unban' : 'Ban', '/admin/users/' + u.id, {banned: !u.banned_at}), del('/admin/users/' + u.id, u.username))])],
      labs: async () => [el('div', {className: 'row'}, search(), link('#/admin/labs?status=pending', 'waiting for approval')), ...await list('/admin/labs?' + query, ['Lab', 'Author', 'Changed', 'Status', ''], l => [
        link('#/labs/' + l.id, l.title), l.author, date(l.updated_at), l.status,
        el('div', {className: 'row'}, l.status === 'draft' ? '' : l.status === 'pending' ? approve(l) : set(l.status === 'archived' ? 'Publish' : 'Archive', '/admin/labs/' + l.id, {status: l.status === 'archived' ? 'published' : 'archived'}),
          del('/admin/labs/' + l.id, l.title + ' and the progress of everyone on it (Archive keeps that)'))])],
      classes: async () => [search(), ...await list('/admin/classrooms?' + query, ['Class', 'Owner', 'Members', 'Since', ''], c => [
        link('#/classes/' + c.id, c.name), link('#/users/' + c.owner, c.owner), c.members, date(c.created_at),
        del('/admin/classrooms/' + c.id, c.name + ', with its members and due dates')])],
      images: async () => [table(['Image', 'On top of', 'Labs', 'Status', ''], (await get('/admin/images')).items.map(i => [
        `${i.slug}:${i.version}`, i.base, i.labs, i.status,
        el('div', {className: 'row'}, set(i.status === 'ready' ? 'Deprecate' : 'Mark ready', '/admin/images/' + i.id, {status: i.status === 'ready' ? 'deprecated' : 'ready'}),
          del('/admin/images/' + i.id, i.slug))]))],
      categories: async () => [table(['Category', 'Slug', 'Labs', ''], (await get('/categories')).items.map(c => [c.name, c.slug, c.labs,
        el('div', {className: 'row'}, edit(c.slug, v => call('PATCH', '/admin/categories/' + c.id, v), field('Name', el('input', {name: 'name', value: c.name, required: true}))),
          del('/admin/categories/' + c.id, c.name))])), el('p'),
        form({className: 'narrow'}, 'Add', async v => { await call('POST', '/admin/categories', v); await show(); },
          field('Name', el('input', {name: 'name', required: true})), field('Slug', el('input', {name: 'slug', required: true, pattern: '[a-z0-9\\-]{2,40}'})))],
      audit: () => list('/admin/audit', ['When', 'Who', 'What', 'On', ''], a => [
        new Date(a.created_at).toLocaleString(), a.actor ?? 'deleted user', a.action, `${a.target_type} ${a.target_id}`, el('code', {}, JSON.stringify(a.metadata))]),
    }[tab];
    if (!body) throw new Error('There is no such page.');
    return [el('h1', {}, 'Admin'), tabs, ...await body()];
  },

  login: (_, q) => account('Log in', '/auth/login', q, link('#/register?' + q, 'Create an account'),
    field('Username or email', el('input', {name: 'login', autocomplete: 'username', required: true, autofocus: true})),
    field('Password', el('input', {name: 'password', type: 'password', autocomplete: 'current-password', required: true}))),

  register: (_, q) => account('Create an account', '/auth/register', q, link('#/login?' + q, 'I already have one'),
    field('Username', el('input', {name: 'username', autocomplete: 'username', required: true, pattern: '[A-Za-z0-9_]{3,20}', title: '3 to 20 letters, digits or _', autofocus: true})),
    field('Email', el('input', {name: 'email', type: 'email', autocomplete: 'email', required: true})),
    newPassword('password', 'Password, 8 characters or more with a letter and a digit')),
};

const classFields = c => [
  field('Name', el('input', {name: 'name', value: c.name, required: true, maxLength: 80})),
  field('Description', el('textarea', {name: 'description', value: c.description, maxLength: 1000})),
  field('Who gets in', select({name: 'join_mode', value: c.join_mode}, [['open', 'anyone with the code'], ['request', 'those I accept']]))];

function profile(u, empty) {
  return [el('h1', {}, u.display_name || u.username), el('p', {className: 'meta'}, '@' + u.username, u.created_at ? el('span', {}, 'since ' + date(u.created_at)) : ''),
    u.avatar_url ? el('img', {src: u.avatar_url, alt: '', width: 96, height: 96, referrerPolicy: 'no-referrer'}) : '',
    md(u.bio), el('h2', {}, 'Labs'),
    u.progress.length ? table(['Lab', 'Steps', 'Last step'], u.progress.map(p => [link('#/labs/' + p.lab_id, p.title),
      el('span', {className: p.completed ? 'ok' : ''}, el('meter', {max: p.steps, value: p.done}), ` ${p.done}/${p.steps}`), date(p.last_step_at)]))
      : dim(empty)];
}

// only our paths, no redirect to other sites
const nextUrl = q => {
  const u = new URL(q.get('next') || '/#/labs', location.origin);
  return u.origin === location.origin ? u.href : '/';
};

async function logIn(path, body) {
  const s = await call('POST', path, body);
  token = s.access_token;
  me = await get('/me');
}

const account = (title, path, q, other, ...fields) => [el('h1', {}, title),
  form({className: 'narrow'}, title, async v => { await logIn(path, v); location.href = nextUrl(q); }, ...fields), el('p'), el('p', {}, other)];

// checks from the proto: kind -> label and fields
const kinds = {
  fileExists: ['a file or directory exists', {path: '/root/file'}],
  fileContains: ['a file contains', {path: '/root/file', substring: 'text'}],
  userExists: ['a user exists', {name: 'user'}],
  groupMember: ['a user is in a group', {user: 'user', group: 'group'}],
  processRunning: ['a process runs', {cmdlineContains: 'part of its command'}],
  portListening: ['something listens on a port', {port: '8080'}],
  script: ['a script exits with 0', {source: "test -d /root/projects || { echo 'no ~/projects yet'; exit 1; }"}],
};

function checkEditor(check) {
  const row = el('div', {className: 'check'});
  let kind = Object.keys(check)[0];
  const pick = select({ariaLabel: 'What to check', value: kind}, Object.entries(kinds).map(([k, [label]]) => [k, label]));
  let inputs;
  function draw() {
    inputs = Object.entries(kinds[kind][1]).map(([name, placeholder]) => el(kind === 'script' ? 'textarea' : 'input',
      {name: '', className: 'code', placeholder, ariaLabel: name, required: true, value: check[kind]?.[name] ?? '', key: name, type: name === 'port' ? 'number' : 'text'}));
    row.replaceChildren(pick, ...inputs, button('Remove', () => row.remove()));
  }
  pick.onchange = () => { kind = pick.value; draw(); };
  row.read = () => ({[kind]: {...check[kind], ...Object.fromEntries(inputs.map(i => [i.key, i.key === 'port' ? +i.value : i.value]))}});
  draw();
  return row;
}

function stepEditor(s) {
  const title = el('input', {value: s.title, required: true});
  const text = el('textarea', {value: s.instructions});
  const hint = el('input', {value: s.hint});
  const list = el('div');
  list.append(...(s.check_spec?.checks ?? [{fileExists: {}}]).map(checkEditor));
  const box = el('fieldset', {}, field('Step', title), field('Instructions', text), field('Hint', hint),
    dim('Passes when all of these are true:'), list,
    el('div', {className: 'row'}, button('Add a check', () => list.append(checkEditor({fileExists: {}}))),
      button('Up', () => box.previousElementSibling?.before(box)), button('Down', () => box.nextElementSibling?.after(box)),
      button('Delete the step', () => box.remove())));
  box.read = () => ({id: s.id, title: title.value, instructions: text.value, hint: hint.value, check_spec: {checks: [...list.children].map(c => c.read())}});
  return box;
}

// members: only after login
const routes = [
  [/^\/?$/, 'home'], [/^\/labs$/, 'labs'], [/^\/labs\/(\d+)$/, 'lab'], [/^\/users\/(\w+)$/, 'user'], [/^\/login$/, 'login'], [/^\/register$/, 'register'],
  [/^\/mylabs$/, 'mylabs', 'members'], [/^\/edit(?:\/(\d+))?$/, 'edit', 'members'], [/^\/me$/, 'me', 'members'],
  [/^\/classes$/, 'classes', 'members'], [/^\/classes\/(\d+)$/, 'class', 'members'], [/^\/admin(?:\/(\w+))?$/, 'admin', 'members'],
];

let shown = 0;
async function show() {
  const [path, query = ''] = location.hash.slice(1).split('?');
  const n = ++shown;
  let kids;
  try {
    const [match, view, members] = routes.map(([re, ...r]) => [path.match(re), ...r]).find(([m]) => m) ?? [];
    if (!match) throw new Error('There is no such page.');
    if (members && !me) return location.replace('#/login?next=' + encodeURIComponent('/' + location.hash));
    kids = await views[view](match[1], new URLSearchParams(query));
  } catch (e) {
    kids = [el('h1', {}, 'Sorry'), el('p', {}, e.message)];
  }
  if (n !== shown) return; // another link was clicked while this one loaded
  $('page').replaceChildren(...kids);
  const h1 = $('page').querySelector('h1');
  document.title = path.length > 1 && h1 ? h1.textContent + ' - Shellcamp' : 'Shellcamp';
  $('page').querySelector('[autofocus]')?.focus();
  navigation();
}

function navigation() {
  $('account').replaceChildren(...(me ? [link('#/classes', 'Classes'), link('#/mylabs', 'My labs'), me.role === 'admin' ? link('#/admin', 'Admin') : '',
    link('#/me', me.username), button('Log out', async () => {
      await call('POST', '/auth/logout');
      token = me = null;
      location.href = '/';
    })] : [link('#/login', 'Log in'), link('#/register', 'Register')]));
}

addEventListener('hashchange', () => { scrollTo(0, 0); show(); });
get('/me').then(u => me = u, () => {}).then(show);
