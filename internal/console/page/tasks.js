import { act, ask, h, notice, sendKey, show, t, time, when } from './dom.js'
import { api, link } from './link.js'

const states = {
  queued: ['◐', () => t('в очереди', 'queued')],
  running: ['◐', () => t('работает', 'working')],
  waiting: ['◆', () => t('ждёт вас', 'waits for you')],
  done: ['●', () => t('готово', 'done')],
  failed: ['×', () => t('ошибка', 'failed')],
  cancelled: ['○', () => t('остановлено', 'stopped')],
  interrupted: ['○', () => t('прервано', 'interrupted')],
}
const active = (state) => ['queued', 'running', 'waiting'].includes(state)

const kinds = {
  you: () => t('вы', 'you'),
  agent: () => t('агент', 'agent'),
  command: () => t('команда', 'command'),
  edit: () => t('правка', 'edit'),
  read: () => t('чтение', 'read'),
  search: () => t('поиск', 'search'),
  plan: () => t('план', 'plan'),
  note: () => t('заметка', 'note'),
}

const shape = (state) => h('span', { class: 'shape ' + state, role: 'img', 'aria-label': states[state][1]() }, states[state][0])
const agentName = (id) => ({ codex: 'Codex', claude: 'Claude' })[id] ?? id

export default (id) => (id ? detail(id) : list())

function list() {
  const rows = h('ul', { class: 'rows' })
  const project = h('select', { name: 'project', required: true, 'aria-label': t('Проект', 'Project') })
  const agent = h('select', { name: 'agent', required: true, 'aria-label': t('Агент', 'Agent') })
  const problem = h('p', { class: 'warn' })
  const send = h('button', { class: 'main' }, t('Передать', 'Hand over'))

  // The first choice is the project used last; later pushes keep the owner's.
  function options(select, items) {
    const chosen = select.value
    show(select, ...items.map(([value, text, disabled]) => h('option', { value, disabled }, text)))
    if (items.some(([value]) => value === chosen)) select.value = chosen
  }

  return {
    title: t('Задачи', 'Tasks'),
    topics: ['tasks', 'projects'],
    update(topic, body) {
      if (topic === 'tasks') {
        show(rows, body.tasks.length ? body.tasks.map((task) => h('li', {},
          h('a', { class: 'row', id: 'task-' + task.id, href: '#/tasks/' + encodeURIComponent(task.id) },
            shape(task.state),
            h('span', { class: 'grow' },
              h('strong', {}, task.title),
              h('small', {}, active(task.state) && task.activity ? task.activity : states[task.state][1]())),
            h('small', { class: 'meta' }, agentName(task.agent), ' · ', task.project, h('br'), when(task.updatedAt)))))
          : h('li', { class: 'empty' }, t('Задач ещё не было.', 'No tasks yet.')))
      }
      if (topic === 'projects') {
        const recent = [...body.projects].sort((a, b) => (b.lastUsed ?? '').localeCompare(a.lastUsed ?? ''))
        options(project, recent.map(({ id, name }) => [id, name]))
        const ready = body.agents.filter((one) => one.ready)
        options(agent, [...ready, ...body.agents.filter((one) => !one.ready)].map(({ id, label, ready }) => [id, label, !ready]))
        send.disabled = !recent.length || !ready.length
        show(problem, !recent.length ? h('a', { href: '#/projects' }, t('Сначала добавьте проект', 'Add a project first'))
          : !ready.length && (body.agents.map((one) => one.problem).filter(Boolean).join(' ') || t('Агенты недоступны', 'No agent is available')))
      }
    },
    nodes: [
      h('h1', {}, t('Задачи', 'Tasks')),
      h('form', {
        class: 'card', onsubmit: act(async (form) => {
          const { text, project, agent } = form.elements
          const { taskId } = await link.request('tasks.start', { agent: agent.value, projectId: project.value, text: text.value.trim() })
          form.reset()
          location.hash = '#/tasks/' + encodeURIComponent(taskId)
        }),
      },
      h('label', { class: 'hidden', for: 'new-task' }, t('Новая задача', 'New task')),
      h('textarea', { id: 'new-task', name: 'text', rows: 3, required: true, placeholder: t('Что сделать?', 'What should be done?'), onkeydown: sendKey }),
      problem,
      h('div', { class: 'buttons' }, agent, project, send)),
      rows,
    ],
  }
}

function detail(id) {
  const topic = 'task:' + id
  const head = h('div', { class: 'head' })
  const question = h('div')
  const steps = h('ol', { class: 'log' })
  const result = h('div')
  const follow = h('form', {
    class: 'card', onsubmit: act(async (form) => {
      await link.request('tasks.follow', { taskId: id, text: form.elements.text.value.trim() })
      form.reset()
      notice(t('Передано', 'Sent'))
    }),
  },
  h('label', { class: 'hidden', for: 'follow' }, t('Продолжить', 'Continue')),
  h('textarea', { id: 'follow', name: 'text', rows: 2, required: true, placeholder: t('Продолжить или уточнить', 'Continue or steer'), onkeydown: sendKey }),
  h('div', { class: 'buttons' }, h('button', { class: 'main' }, t('Передать', 'Send'))))

  const seen = new Set()
  let asked // the id of the question on the screen
  let shown // the result on the screen
  let title = t('Задача', 'Task')
  let closed = false

  // The topic holds the last steps, the log all of them.
  function add(entries) {
    const end = document.getElementById('main')
    const follows = end && end.scrollHeight - end.scrollTop - end.clientHeight < 80
    for (const entry of entries) {
      if (seen.has(entry.seq)) continue
      seen.add(entry.seq)
      const item = step(entry)
      item.seq = entry.seq
      let after = steps.lastElementChild
      while (after && after.seq > entry.seq) after = after.previousElementSibling
      after ? after.after(item) : steps.prepend(item)
    }
    if (follows && steps.childElementCount) steps.lastElementChild.scrollIntoView({ block: 'nearest' })
  }

  api('GET', `tasks/${encodeURIComponent(id)}/log`).then((entries) => { if (!closed) add(entries) }, (error) => notice(error.message, true))

  return {
    title,
    topics: [topic, 'tasks'],
    nodes: [h('p', {}, h('a', { href: '#/tasks' }, t('← Все задачи', '← All tasks'))), head, question, steps, result, follow],
    update(name, task) {
      if (name !== topic) return
      document.title = task.title + ' · VEQRI'
      const running = active(task.state)
      show(head,
        h('h1', {}, task.title),
        h('p', { class: 'state' }, shape(task.state), ' ',
          [states[task.state][1](), agentName(task.agent), task.project, t('начата ', 'started ') + when(task.createdAt)].join(' · ')),
        running && task.activity && h('p', { class: 'quiet', role: 'status' }, task.activity),
        task.error && h('p', { class: 'warn' }, task.error),
        h('div', { class: 'buttons' }, running
          ? h('button', { id: 'stop', onclick: act(async () => {
            if (await ask(t('Остановить задачу?', 'Stop the task?'), t('Уже сделанные изменения останутся в папке.', 'Changes made so far stay in the folder.'), t('Остановить', 'Stop'))) {
              await link.request('tasks.cancel', { taskId: id })
            }
          }) }, t('Остановить', 'Stop'))
          : h('button', { id: 'dismiss', onclick: act(async () => {
            await link.request('tasks.dismiss', { taskId: id })
            location.hash = '#/tasks'
          }) }, t('Убрать из списка', 'Remove from the list'))))
      if (asked !== task.request?.id) {
        asked = task.request?.id
        show(question, asked && questionCard(task.request, task.waitingRequests))
      }
      add(task.log)
      if (shown !== task.result) {
        shown = task.result
        show(result, shown && answer(id, task))
      }
    },
    close() { closed = true },
  }
}

function step({ at, kind, text }) {
  const lines = text.split('\n')
  const long = lines.length > 8 || text.length > 700
  const body = h(['command', 'edit', 'read', 'search'].includes(kind) ? 'code' : 'span', { class: 'text' }, text)
  return h('li', { class: kind },
    h('time', { datetime: at }, time(at)),
    h('span', { class: 'kind' }, kinds[kind]?.() ?? kind),
    long ? h('details', {}, h('summary', {}, lines[0].slice(0, 160) + '…'), body) : body)
}

function questionCard(request, waiting) {
  const answers = (request.questions ?? []).map((question) => {
    const type = question.multi ? 'checkbox' : 'radio'
    return h('fieldset', { 'data-question': question.id },
      h('legend', {}, question.text),
      question.options.map((option) => h('label', { class: 'option' }, h('input', { type, name: question.id, value: option.key }), option.label)),
      question.free && h('label', {}, t('Свой ответ', 'Your own answer'), h('input', { type: 'text', autocomplete: 'off' })))
  })
  const form = h('form', { class: 'card question', 'aria-label': t('Вопрос агента', 'The agent asks'), onsubmit: (event) => event.preventDefault() },
    h('h2', {}, h('span', { class: 'shape waiting', 'aria-hidden': 'true' }, '◆'), ' ', request.title, waiting > 1 && h('small', {}, t(` · ещё ${waiting - 1}`, ` · ${waiting - 1} more`))),
    request.detail && h('pre', {}, request.detail),
    request.reason && h('p', { class: 'quiet' }, request.reason),
    request.risky && h('p', { class: 'warn' }, t('Рискованное действие: прочитайте команду целиком.', 'This is risky: read the whole command.')),
    ...answers,
    h('div', { class: 'buttons' }, request.choices.map((choice) => h('button', {
      type: 'button', class: choice.allows && !request.risky ? 'main' : undefined, onclick: act(async () => {
        if (choice.allows && request.risky && !await ask(t('Точно разрешить?', 'Allow it for sure?'), request.detail, choice.label)) return
        const given = choice.allows ? answers.map(collect).filter(({ options, text }) => options.length || text) : []
        await link.request('tasks.answer', { requestId: request.id, choice: choice.key, ...(given.length && { answers: given }) })
      }),
    }, choice.label))))
  return form
}

function collect(set) {
  return {
    id: set.dataset.question,
    options: [...set.querySelectorAll('input:checked')].map((input) => input.value),
    text: set.querySelector('input[type=text]')?.value.trim() || undefined,
  }
}

function answer(id, task) {
  const text = h('div', { class: 'result' }, task.result)
  const more = task.resultLength > task.result.length && h('button', { onclick: act(async () => {
    text.textContent = await whole(id)
    more.remove()
  }) }, t('Показать полностью', 'Show all of it'))
  return h('section', {},
    h('h2', {}, t('Результат', 'Result')),
    text,
    h('div', { class: 'buttons' }, more, h('button', { onclick: act(async () => {
      await navigator.clipboard.writeText(more?.isConnected ? await whole(id) : text.textContent)
      notice(t('Скопировано', 'Copied'))
    }) }, t('Скопировать', 'Copy'))))
}

async function whole(taskId) {
  let text = ''
  for (let offset = 0; offset !== undefined;) {
    const page = await link.request('tasks.result', { taskId, offset })
    text += page.text
    offset = page.next
  }
  return text
}
