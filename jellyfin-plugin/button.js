// "Ask to delete" on the page of a film or a show.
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
    .jellysweep-box button:disabled { opacity: .5; }` }))

  function dialog(item) {
    style()
    const text = el('p', { role: 'status', textContent: `An admin decides. If they agree, ${item.Type === 'Series' ? 'the whole show, with every season,' : 'this film'} is deleted for everyone after a while.` })
    const close = el('button', { type: 'button', textContent: 'Cancel', onclick: () => box.close() })
    const yes = el('button', { type: 'button', className: 'jellysweep-main', textContent: 'Ask to delete', onclick: async () => {
      yes.disabled = true
      let said
      try {
        const res = await call('POST', `${item.Id}/RequestDeletion`)
        const r = await res.json().catch(() => ({}))
        said = r.message || r.error
      } catch { /* said below */ }
      text.textContent = said || "Jellysweep didn't answer. Try again."
      yes.remove()
      close.textContent = 'Close'
      close.focus()
    } })
    const box = el('dialog', { className: 'jellysweep-box', onclose: () => box.remove() }, el('h2', { textContent: `Delete “${item.Name}”?` }), text, yes, close)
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
    bar.querySelector('.btnJellysweep')?.remove()
    const item = await ApiClient.getItem(ApiClient.getCurrentUserId(), id)
    if (!['Movie', 'Series'].includes(item.Type) || !(await call('GET', id)).ok || bar.querySelector('.btnJellysweep')) return
    const button = el('button', { type: 'button', className: 'button-flat btnJellysweep detailButton emby-button', title: 'Ask to delete', onclick: () => dialog(item) },
      el('div', { className: 'detailButton-content' }, el('span', { className: 'material-icons detailButton-icon auto_delete', 'aria-hidden': 'true' })))
    button.setAttribute('aria-label', 'Ask to delete')
    bar.insertBefore(button, bar.querySelector('.btnMoreCommands'))
  }

  document.addEventListener('viewshow', e => {
    if (e.target.id === 'itemDetailPage' || e.target.classList?.contains('itemDetailPage')) show(e.target).catch(() => {})
  })
})()
