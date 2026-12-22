// Small helpers shared by the pages. Text from the core is always added as text,
// never as HTML.

let lang = navigator.language.startsWith('ru') ? 'ru' : 'en'

export const getLang = () => lang
export function setLang(value) {
  lang = value
  document.documentElement.lang = value
}

// t picks the text for the owner's language.
export const t = (ru, en) => (lang === 'ru' ? ru : en)

export function h(tag, props, ...children) {
  const node = document.createElement(tag)
  for (const [name, value] of Object.entries(props ?? {})) {
    if (value === undefined || value === null || value === false) continue
    if (name.startsWith('on')) node.addEventListener(name.slice(2), value)
    else if (name === 'value' || name === 'checked') node[name] = value
    else node.setAttribute(name, value === true ? '' : value)
  }
  node.append(...children.flat().filter((child) => child !== undefined && child !== null && child !== false))
  return node
}

// show replaces what a container holds and keeps the keyboard where it was.
export function show(container, ...nodes) {
  const id = container.contains(document.activeElement) ? document.activeElement.id : ''
  container.replaceChildren(...nodes.flat().filter(Boolean))
  if (id) document.getElementById(id)?.focus({ preventScroll: true })
}

export function qr({ size, path }) {
  const ns = 'http://www.w3.org/2000/svg'
  const svg = document.createElementNS(ns, 'svg')
  svg.setAttribute('viewBox', `-4 -4 ${size + 8} ${size + 8}`)
  svg.setAttribute('class', 'qr')
  svg.setAttribute('role', 'img')
  svg.setAttribute('aria-label', t('QR-код для подключения', 'QR code for pairing'))
  const dark = document.createElementNS(ns, 'path')
  dark.setAttribute('d', path)
  svg.append(dark)
  return svg
}

export const time = (at) => new Intl.DateTimeFormat(lang, { hour: '2-digit', minute: '2-digit' }).format(new Date(at))

export function when(at) {
  const date = new Date(at)
  const minutes = Math.round((Date.now() - date) / 60000)
  if (minutes < 1) return t('только что', 'just now')
  if (minutes < 60) return t(`${minutes} мин назад`, `${minutes} min ago`)
  if (date.toDateString() === new Date().toDateString()) return time(at)
  return new Intl.DateTimeFormat(lang, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }).format(date)
}

let hideNotice
export function notice(text, bad = false) {
  const box = document.getElementById('notice')
  box.textContent = text
  box.className = bad ? 'on bad' : 'on'
  clearTimeout(hideNotice)
  hideNotice = setTimeout(() => (box.className = ''), bad ? 7000 : 2500)
}

// act runs what a button does: one click at a time, and a failure is said aloud.
export function act(work) {
  return async (event) => {
    event.preventDefault()
    const form = event.currentTarget
    const button = event.submitter ?? form
    if (button.getAttribute('aria-busy') === 'true') return
    button.setAttribute('aria-busy', 'true')
    try {
      await work(form)
    } catch (error) {
      notice(error.message, true)
    } finally {
      button.removeAttribute('aria-busy')
    }
  }
}

// ask is a yes-or-no question. The marker starts on "no".
export function ask(question, detail, yes) {
  return new Promise((resolve) => {
    const dialog = h('dialog', { 'aria-labelledby': 'ask', onclose: () => { dialog.remove(); resolve(dialog.returnValue === 'yes') } },
      h('form', { method: 'dialog' },
        h('h2', { id: 'ask' }, question),
        detail && h('p', {}, detail),
        h('div', { class: 'buttons' },
          h('button', { value: 'no', autofocus: true }, t('Отмена', 'Cancel')),
          h('button', { value: 'yes', class: 'danger' }, yes))))
    document.body.append(dialog)
    dialog.showModal()
  })
}

// Command or Control with Enter sends a text.
export function sendKey(event) {
  if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) {
    event.preventDefault()
    event.currentTarget.form.requestSubmit()
  }
}
