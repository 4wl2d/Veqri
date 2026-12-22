import { act, h, notice, show, t } from './dom.js'
import { api } from './link.js'

const words = {
  works: ['●', () => t('работает', 'works')],
  starting: ['◐', () => t('запускается', 'starting')],
  wait: ['◆', () => t('ждёт вас', 'waits for you')],
  off: ['○', () => t('выключено', 'off')],
}

export default function overview() {
  const list = h('ul', { class: 'parts' })
  const version = h('p', { class: 'quiet version' })
  let timer
  let closed = false

  async function refresh() {
    clearTimeout(timer)
    try {
      const status = await api('GET', 'status')
      if (closed) return
      show(list, ...status.parts.map(part))
      version.textContent = 'VEQRI ' + status.version
    } catch (error) {
      if (closed) return
      show(list, h('li', { class: 'empty' }, error.message))
    }
    timer = setTimeout(refresh, 5000)
  }

  function part({ id, title, state, text, link }) {
    const [shape, word] = words[state]
    const turn = (on) => act(async () => {
      await api('POST', 'network', { on })
      await refresh()
    })
    return h('li', { class: state },
      h('span', { class: 'shape', role: 'img', 'aria-label': word() }, shape),
      h('div', {},
        h('h2', {}, title),
        h('p', {}, text),
        link && h('a', { id: 'open-' + id, href: link, target: '_blank', rel: 'noreferrer' }, t('Открыть страницу Tailscale', 'Open the Tailscale page'))),
      id === 'network' && h('button', { id: 'turn-network', onclick: turn(state === 'off') },
        state === 'off' ? t('Включить', 'Turn on') : t('Выключить', 'Turn off')))
  }

  refresh()
  return {
    title: t('Обзор', 'Overview'),
    nodes: [
      h('h1', {}, t('Обзор', 'Overview')),
      list,
      h('section', {},
        h('h2', {}, t('Заметки', 'Notes')),
        h('p', {}, t('Все заметки одним файлом Markdown.', 'All notes as one Markdown file.')),
        h('a', { class: 'button', href: '/console/api/notes.md', download: true, onclick: () => notice(t('Сохраняю', 'Saving')) },
          t('Скачать заметки', 'Download notes'))),
      version,
    ],
    close() {
      closed = true
      clearTimeout(timer)
    },
  }
}
