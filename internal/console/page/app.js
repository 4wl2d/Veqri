import { act, getLang, h, setLang, show, t } from './dom.js'
import { api, link } from './link.js'
import devices from './devices.js'
import overview from './overview.js'
import projects from './projects.js'
import settings from './settings.js'
import tasks from './tasks.js'

const pages = { '': overview, tasks, projects, devices, settings }
const always = ['settings', 'tasks']
let current

function shell() {
  const item = (path, text) => h('a', { href: '#/' + path, id: 'nav-' + (path || 'home') }, text)
  show(document.body,
    h('a', { class: 'skip', href: '#main', onclick: (event) => { event.preventDefault(); document.getElementById('main').focus() } },
      t('К содержанию', 'Skip to content')),
    h('header', {},
      h('a', { class: 'brand', href: '#/' }, 'VEQRI'),
      h('nav', { 'aria-label': t('Разделы', 'Sections') },
        item('', t('Обзор', 'Overview')),
        item('tasks', t('Задачи', 'Tasks')),
        item('projects', t('Проекты', 'Projects')),
        item('devices', t('Устройства', 'Devices')),
        item('settings', t('Настройки', 'Settings'))),
      h('div', { id: 'link', role: 'status' })),
    h('main', { id: 'main', tabindex: '-1' }),
    h('div', { id: 'notice', role: 'status' }))
  showLink()
  showWaiting()
}

function showLink() {
  const box = document.getElementById('link')
  if (!box) return
  if (link.state === 'elsewhere') {
    show(box, h('p', {}, t('Консоль открыта в другой вкладке.', 'The console is open in another tab.')),
      h('button', { onclick: act(() => link.open()) }, t('Продолжить здесь', 'Continue here')))
  } else {
    show(box, link.state === 'connecting' && h('p', {}, t('Подключаюсь…', 'Connecting…')))
  }
}

function showWaiting() {
  const waiting = (link.value('tasks')?.tasks ?? []).filter((task) => task.state === 'waiting').length
  const item = document.getElementById('nav-tasks')
  if (item) show(item, t('Задачи', 'Tasks'), waiting > 0 && h('span', { class: 'badge', 'aria-label': t('ждут ответа', 'waiting for you') }, String(waiting)))
}

function route() {
  const [name, argument] = location.hash.replace(/^#\/?/, '').split('/')
  const build = pages[name] ?? overview
  current?.close?.()
  current = build(argument && decodeURIComponent(argument))
  document.title = current.title + ' · VEQRI'
  for (const item of document.querySelectorAll('nav a')) {
    if (item.id === 'nav-' + (name || 'home')) item.setAttribute('aria-current', 'page')
    else item.removeAttribute('aria-current')
  }
  const main = document.getElementById('main')
  main.replaceChildren(...current.nodes)
  main.scrollTop = 0
  const topics = [...new Set([...always, ...(current.topics ?? [])])]
  link.watch(topics, received)
  for (const topic of topics) if (link.value(topic)) current.update?.(topic, link.value(topic))
}

function received(topic, body) {
  if (topic === 'settings' && body.lang !== getLang()) {
    const focused = document.activeElement?.id
    setLang(body.lang)
    shell()
    route()
    document.getElementById(focused)?.focus()
    return
  }
  if (topic === 'tasks') showWaiting()
  current.update?.(topic, body)
}

function signIn(reason) {
  current?.close?.()
  current = undefined
  show(document.body, h('main', { class: 'door' },
    h('h1', {}, 'VEQRI'),
    h('p', {}, reason ?? t('Откройте эту страницу командой в терминале:', 'Open this page with a command in the terminal:')),
    h('pre', {}, 'veqri console')))
}

async function start() {
  const code = location.hash.match(/^#open=(\w+)$/)?.[1]
  if (code) {
    history.replaceState(null, '', '/')
    try {
      await api('POST', 'session', { code })
    } catch (error) {
      signIn(error.message)
      return
    }
  }
  try {
    setLang((await api('GET', 'status')).lang)
  } catch (error) {
    if (!document.querySelector('.door')) signIn(error.message)
    return
  }
  shell()
  route()
  addEventListener('hashchange', () => {
    route()
    document.getElementById('main').focus({ preventScroll: true })
  })
  document.addEventListener('linkstate', showLink)
  link.open()
}

document.addEventListener('signedout', () => { if (!document.querySelector('.door')) signIn() })
start()
