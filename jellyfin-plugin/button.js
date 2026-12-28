// "Keep or delete" on the page of a film or a show, when it leaves, and the answer
// to one's own request. Its row is shared with RPCU Party's button.
(() => {
  const el = (tag, props = {}, ...children) => {
    const e = document.createElement(tag)
    for (const [k, v] of Object.entries(props)) k in e ? (e[k] = v) : e.setAttribute(k, v)
    e.append(...children.filter(Boolean))
    return e
  }

  const call = (method, path) => fetch(ApiClient.getUrl(`JellysweepButton/Items/${path}`), {
    method, headers: { Authorization: `MediaBrowser Token="${ApiClient.accessToken()}"` },
  })

  const style = () => document.getElementById('jellysweep-style') || document.head.append(el('style', { id: 'jellysweep-style', textContent: `
    .jellysweep-box { width: min(420px, calc(100vw - 32px)); box-sizing: border-box; padding: 24px; border: 1px solid rgb(255 255 255 / .12); border-radius: 16px;
      background: #18213a; color: #eef2fb; font: inherit; }
    .jellysweep-box::backdrop { background: rgb(0 0 0 / .6); }
    .jellysweep-box h2 { margin: 0 0 4px; font-size: 1.3em; font-weight: 600; }
    .jellysweep-box p { margin: 6px 0 14px; opacity: .8; }
    .jellysweep-box button { display: block; box-sizing: border-box; width: 100%; margin: 8px 0 0; padding: 11px 16px; border: 1px solid rgb(255 255 255 / .16); border-radius: 12px;
      background: rgb(255 255 255 / .06); color: inherit; font: inherit; cursor: pointer; }
    .jellysweep-box button:hover, .jellysweep-box button:focus-visible { border-color: #42b0e5; outline: none; }
    .jellysweep-box .jellysweep-main { background: #e5484d; border-color: #e5484d; color: #fff; font-weight: 600; }
    .jellysweep-box .jellysweep-keep { background: #42b0e5; border-color: #42b0e5; color: #071225; font-weight: 600; }
    .jellysweep-box button:disabled { opacity: .5; }
    .rpcu-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; margin: 0 0 1.2em; }
    .rpcu-actions:empty { display: none; }
    .layout-mobile .rpcu-actions { justify-content: center; margin-top: .6em; }
    .rpcu-action { display: inline-flex; align-items: center; gap: 8px; margin: 0; padding: 9px 16px; border: 1px solid rgb(255 255 255 / .18); border-radius: 999px; background: rgb(255 255 255 / .08); color: inherit; font: inherit; font-weight: 500; cursor: pointer; }
    .rpcu-action:hover, .rpcu-action:focus-visible { border-color: #42b0e5; background: rgb(66 176 229 / .2); outline: none; }
    .rpcu-action .material-icons { font-size: 1.3em; }
    .jellysweep-note { padding: 4px 12px; border-radius: 999px; background: rgb(66 176 229 / .18); color: #bfe6fa; font-size: .92em; }
    .jellysweep-note.leaving { background: rgb(229 72 77 / .22); color: #ffc9cb; }
    .jellysweep-note.declined { background: rgb(255 255 255 / .12); color: inherit; }` }))

  const day = t => new Date(t).toLocaleDateString([], { day: 'numeric', month: 'long', year: 'numeric' })
  // notes say in a few words what is planned for a title, and what became of one's own request.
  function notes(s) {
    const say = [], yours = s.yours, mine = what => yours?.wants === what && yours.status === 'pending'
    if (s.forever) say.push(['Kept forever'])
    else if (s.protectedUntil) say.push([`Kept until ${day(s.protectedUntil)}`])
    else if (s.deleteAt) {
      const days = Math.ceil((new Date(s.deleteAt) - Date.now()) / 86400000)
      say.push([`${days > 1 ? `Leaving in ${days} days` : days === 1 ? 'Leaving tomorrow' : 'Leaving soon'}${s.keepRequested && !mine('keep') ? ', someone asked to keep it' : ''}`, 'leaving'])
    } else if (s.keepRequested && !mine('keep')) say.push(['Someone asked to keep it'])
    else if (s.deletionRequested && yours?.wants !== 'delete') say.push(['Someone asked to delete it', 'leaving'])
    if (yours) say.push([yours.status === 'pending' ? `You asked to ${yours.wants} it, an admin will decide` : `Your request to ${yours.wants} it was ${yours.status}`, yours.status === 'declined' ? 'declined' : ''])
    return say
  }

  // dialog explains, and asks for one of its choices: [label, class, address].
  function dialog(title, about, choices, done) {
    const text = el('p', { role: 'status', textContent: about })
    const close = el('button', { type: 'button', textContent: 'Cancel', onclick: () => box.close() })
    const buttons = choices.map(([label, look, path]) => el('button', { type: 'button', className: look, textContent: label, onclick: async () => {
      for (const b of buttons) b.disabled = true
      let said
      try {
        const res = await call('POST', path)
        const r = await res.json().catch(() => ({}))
        said = r.message || r.error
      } catch { /* said below */ }
      text.textContent = said || "Jellysweep didn't answer. Try again."
      for (const b of buttons) b.remove()
      close.textContent = 'Close'
      close.focus()
      done()
    } }))
    const box = el('dialog', { className: 'jellysweep-box', onclose: () => box.remove() }, el('h2', { textContent: title }), text, ...buttons, close)
    box.addEventListener('click', e => { if (e.target === box) box.close() })
    // Jellyfin's own keys would move the page behind.
    box.addEventListener('keydown', e => e.stopPropagation())
    document.body.append(box)
    box.showModal()
    close.focus()
  }

  async function show(page) {
    const id = new URLSearchParams(location.hash.split('?')[1] || location.search).get('id')
    const under = page.querySelector('.detailPagePrimaryContent')
    if (!id || !under || !window.ApiClient) return
    const clear = () => { for (const e of page.querySelectorAll('.btnJellysweep, .jellysweep-note')) e.remove() }
    clear()
    const item = await ApiClient.getItem(ApiClient.getCurrentUserId(), id)
    if (!['Movie', 'Series'].includes(item.Type)) return
    const res = await call('GET', id)
    if (res.status === 404) return
    const status = res.ok ? await res.json() : {}
    // Another title was opened meanwhile.
    if (new URLSearchParams(location.hash.split('?')[1] || location.search).get('id') !== id) return
    clear()
    style()
    const again = () => show(page).catch(() => {})
    const it = item.Type === 'Series' ? 'the whole show, with every season,' : 'this film'
    const keep = !status.forever && !status.unkeepable && !status.keepRequested
    const drop = !status.protectedUntil && !status.deleteAt && !status.deletionRequested
    const row = page.querySelector('.rpcu-actions') || el('div', { className: 'rpcu-actions focuscontainer-x' })
    if (!row.isConnected) under.prepend(row)
    if (keep || drop) {
      const label = keep && drop ? 'Keep or delete' : drop ? 'Ask to delete' : status.protectedUntil ? 'Ask to keep forever' : 'Ask to keep'
      row.append(el('button', { type: 'button', className: 'btnJellysweep rpcu-action emby-button', onclick: () => dialog(
        keep && drop ? `Keep or delete “${item.Name}”?` : `${drop ? 'Delete' : 'Keep'} “${item.Name}”?`,
        ['An admin decides.', keep && `If you keep it, ${it} is not picked for deletion.`, drop && `If you delete it, ${it} goes away for everyone after a while.`].filter(Boolean).join(' '),
        [keep && !status.protectedUntil && ['Keep it for now', 'jellysweep-keep', `${id}/RequestKeep`],
          keep && ['Keep it forever', status.protectedUntil ? 'jellysweep-keep' : '', `${id}/RequestKeep?forever=true`],
          drop && ['Ask to delete', 'jellysweep-main', `${id}/RequestDeletion`]].filter(Boolean), again) },
      el('span', { className: `material-icons ${drop && !keep ? 'auto_delete' : 'verified_user'}`, 'aria-hidden': 'true' }), label))
    }
    for (const [text, look] of notes(status)) row.append(el('span', { className: `jellysweep-note ${look || ''}`, textContent: text }))
  }

  document.addEventListener('viewshow', e => {
    if (e.target.id === 'itemDetailPage' || e.target.classList?.contains('itemDetailPage')) show(e.target).catch(() => {})
  })
})()
