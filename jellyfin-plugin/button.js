// "Ask to keep" and "Ask to delete" on the page of a film or a show, and when it leaves.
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
    .jellysweep-note { display: inline-block; margin: .6em 0; padding: 4px 12px; border-radius: 999px; background: rgb(66 176 229 / .18); color: #bfe6fa; font-size: .92em; }
    .jellysweep-note.leaving { background: rgb(229 72 77 / .22); color: #ffc9cb; }` }))

  const day = t => new Date(t).toLocaleDateString([], { day: 'numeric', month: 'long', year: 'numeric' })
  // note says in a few words what is planned for a title, if anything.
  function note(s) {
    if (s.forever) return ['Kept forever']
    if (s.protectedUntil) return [`Kept until ${day(s.protectedUntil)}`]
    if (s.deleteAt) {
      const days = Math.ceil((new Date(s.deleteAt) - Date.now()) / 86400000)
      return [`${days > 1 ? `Leaving in ${days} days` : days === 1 ? 'Leaving tomorrow' : 'Leaving soon'}${s.keepRequested ? ', someone asked to keep it' : ''}`, 'leaving']
    }
    if (s.keepRequested) return ['Someone asked to keep it']
    if (s.deletionRequested) return ['Someone asked to delete it', 'leaving']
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
    const bar = page.querySelector('.mainDetailButtons')
    if (!id || !bar || !window.ApiClient) return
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
    const add = (icon, label, onclick) => {
      const button = el('button', { type: 'button', className: 'button-flat btnJellysweep detailButton emby-button', title: label, onclick },
        el('div', { className: 'detailButton-content' }, el('span', { className: `material-icons detailButton-icon ${icon}`, 'aria-hidden': 'true' })))
      button.setAttribute('aria-label', label)
      bar.insertBefore(button, bar.querySelector('.btnMoreCommands'))
    }
    if (!status.forever) {
      add('verified_user', 'Ask to keep', () => dialog(`Keep “${item.Name}”?`,
        status.unkeepable ? 'An admin already decided that it leaves.' : `An admin decides. If they agree, ${it} is not picked for deletion for a while, or never.`,
        status.unkeepable ? [] : [...(status.protectedUntil ? [] : [['Keep it for now', 'jellysweep-keep', `${id}/RequestKeep`]]), ['Keep it forever', status.protectedUntil ? 'jellysweep-keep' : '', `${id}/RequestKeep?forever=true`]], again))
    }
    if (!status.protectedUntil && !status.deleteAt) {
      add('auto_delete', 'Ask to delete', () => dialog(`Delete “${item.Name}”?`, `An admin decides. If they agree, ${it} is deleted for everyone after a while.`, [['Ask to delete', 'jellysweep-main', `${id}/RequestDeletion`]], again))
    }
    const said = note(status)
    if (said) bar.after(el('div', { className: `jellysweep-note ${said[1] || ''}`, textContent: said[0] }))
  }

  document.addEventListener('viewshow', e => {
    if (e.target.id === 'itemDetailPage' || e.target.classList?.contains('itemDetailPage')) show(e.target).catch(() => {})
  })
})()
