import { act, h, notice, show, t } from './dom.js'
import { link } from './link.js'

export default function settings() {
  const fields = h('div', { class: 'fields' }, h('p', { class: 'quiet' }, t('Загружаю…', 'Loading…')))

  const save = (name, read) => act(async (field) => {
    await link.request('settings.set', { [name]: read(field) })
    notice(t('Сохранено', 'Saved'))
  })
  const choice = (name, value, options) => h('select', { id: 'set-' + name, onchange: save(name, (field) => field.value) },
    ...options.map(([key, text]) => h('option', { value: key, selected: key === value }, text)))
  const field = (name, title, hint, control) => h('label', { class: 'field' }, h('span', {}, title, hint && h('small', {}, hint)), control)

  return {
    title: t('Настройки', 'Settings'),
    topics: ['settings'],
    nodes: [h('h1', {}, t('Настройки', 'Settings')), fields],
    update(topic, now) {
      if (topic !== 'settings') return
      const languages = [['ru', 'Русский'], ['en', 'English']]
      show(fields,
        field('lang', t('Язык', 'Language'), t('очки, телефон и эта страница', 'glasses, phone and this page'), choice('lang', now.lang, languages)),
        field('speech', t('Язык речи', 'Spoken language'), '', choice('speech', now.speech, [['auto', t('Определять', 'Detect')], ...languages])),
        field('translateTo', t('Перевод разговора', 'Translate conversations to'), '', choice('translateTo', now.translateTo, languages)),
        field('brain', t('Кто отвечает в чате', 'Who answers in the chat'), '',
          choice('brain', now.brain, [['auto', t('Кто доступен', 'Whoever is available')], ['claude', 'Claude'], ['codex', 'Codex']])),
        field('countdown', t('Пауза перед отправкой задачи', 'Pause before a task is sent'), t('секунд, от 0 до 10', 'seconds, 0 to 10'),
          h('input', { id: 'set-countdown', type: 'number', min: 0, max: 10, required: true, value: now.countdown,
            onchange: (event) => { if (event.currentTarget.reportValidity()) save('countdown', (input) => input.valueAsNumber)(event) } })),
        field('hints', t('Подсказки жестов', 'Gesture hints'), t('последняя строка на очках', 'the last line on the glasses'),
          h('input', { id: 'set-hints', type: 'checkbox', checked: now.hints, onchange: save('hints', (input) => input.checked) })))
    },
  }
}
