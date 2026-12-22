import { act, ask, h, notice, qr, show, t, time, when } from './dom.js'
import { api } from './link.js'

const roles = { glasses: () => t('очки', 'glasses'), phone: () => t('телефон', 'phone') }

export default function devices() {
  const list = h('ul', { class: 'rows' })
  const pairing = h('div', { class: 'card pairing', 'aria-live': 'polite' })
  let timer
  let known // the devices before the code was shown
  let until = 0
  let closed = false

  async function load() {
    clearTimeout(timer)
    try {
      const found = await api('GET', 'devices')
      if (closed) return
      show(list, found.length ? found.map(row) : h('li', { class: 'empty' }, t('Ещё ничего не подключено.', 'Nothing is paired yet.')))
      const added = known && found.find((device) => !known.has(device.id))
      if (added) offer(t(`Подключено: ${added.name}`, `Paired: ${added.name}`))
      else if (known && Date.now() > until) offer(t('Код закончился.', 'The code has expired.'))
    } catch (error) {
      if (closed) return
      show(list, h('li', { class: 'empty' }, error.message))
    }
    timer = setTimeout(load, known ? 1500 : 10000)
  }

  function row(device) {
    return h('li', { class: device.online && 'works' },
      h('span', { class: 'shape', role: 'img', 'aria-label': device.online ? t('на связи', 'online') : t('не на связи', 'offline') }, device.online ? '●' : '○'),
      h('div', { class: 'grow' },
        h('h2', {}, device.name),
        h('p', { class: 'quiet' }, roles[device.role]?.() ?? device.role, ' · ',
          device.online ? t('на связи', 'online') : device.seenAt ? t('последний раз на связи ', 'last seen ') + when(device.seenAt) : t('ещё не подключался', 'never connected'))),
      h('button', { id: 'revoke-' + device.id, onclick: act(async () => {
        const sure = await ask(t(`Отключить «${device.name}»?`, `Disconnect “${device.name}”?`),
          t('Чтобы вернуть устройство, понадобится новый код. Виджет и всплывающие сообщения останутся на нём, пока вы не смените ключ: veqri widget --new.',
            'It needs a new code to come back. It keeps the widget and pop-ups until you change their key: veqri widget --new.'), t('Отключить', 'Disconnect'))
        if (!sure) return
        await api('DELETE', 'devices/' + device.id)
        await load()
      }) }, t('Отключить', 'Disconnect')))
  }

  function offer(text) {
    known = undefined
    show(pairing,
      h('h2', {}, t('Подключить устройство', 'Pair a device')),
      h('p', {}, text ?? t('Очки или телефон получают доступ по коду. Он работает один раз и 10 минут.',
        'Glasses or a phone get access with a code. It works once, for 10 minutes.')),
      h('div', { class: 'buttons' }, h('button', { class: 'main', id: 'pair', onclick: act(pair) }, t('Показать код', 'Show a code'))))
  }

  async function pair() {
    const [before, code] = [await api('GET', 'devices'), await api('POST', 'pair')]
    known = new Set(before.map((device) => device.id))
    until = new Date(code.expires).getTime()
    const local = code.origin.startsWith('http://')
    show(pairing,
      h('h2', {}, t('Введите код на устройстве', 'Enter the code on the device')),
      h('p', { class: 'code' }, code.code.slice(0, 4), ' ', code.code.slice(4)),
      h('p', {}, t('Адрес: ', 'Address: '), h('span', { class: 'path' }, code.origin)),
      local
        ? h('p', { class: 'warn' }, t('Частная сеть ещё не включена, поэтому код подойдёт только программам на этом компьютере.',
          'The private network is not on yet, so only programs on this computer can use the code.'), ' ', h('a', { href: '#/' }, t('Включить', 'Turn it on')))
        : code.qr && qr(code.qr),
      h('p', { class: 'quiet' }, t('Действует до ', 'Works until ') + time(code.expires)),
      h('div', { class: 'buttons' }, h('button', { id: 'pair', onclick: act(pair) }, t('Другой код', 'Another code'))))
    load()
  }

  const widget = h('div', { class: 'card' },
    h('h2', {}, t('Виджет и всплывающие сообщения', 'Widget and pop-ups')),
    h('p', {}, t('Они работают, когда приложение на очках закрыто. Ключ нужен при его сборке.',
      'They work while the app on the glasses is closed. Its build needs the key.')),
    h('div', { class: 'buttons' }, h('button', { id: 'widget', onclick: act(async () => {
      const { key } = await api('GET', 'widget')
      await navigator.clipboard.writeText(key)
      notice(t('Ключ скопирован', 'The key is copied'))
    }) }, t('Скопировать ключ', 'Copy the key'))))

  offer()
  load()
  return {
    title: t('Устройства', 'Devices'),
    nodes: [h('h1', {}, t('Устройства', 'Devices')), list, pairing, widget],
    close() {
      closed = true
      clearTimeout(timer)
    },
  }
}
