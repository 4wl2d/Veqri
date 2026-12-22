import { act, ask, h, notice, show, t, when } from './dom.js'
import { api } from './link.js'

const names = (text) => text.split(',').map((name) => name.trim()).filter(Boolean)

export default function projects() {
  const list = h('ul', { class: 'rows' })
  let edited // the id of the project whose names are being changed

  async function load() {
    try {
      const { projects } = await api('GET', 'projects')
      if (edited) return
      show(list, projects.length ? projects.map(row) : h('li', { class: 'empty' },
        t('Пока ни одного проекта. Добавьте папку, с которой будут работать агенты.', 'No projects yet. Add a folder for the agents to work in.')))
    } catch (error) {
      show(list, h('li', { class: 'empty' }, error.message))
    }
  }

  function row(project) {
    const item = h('li', {})
    const view = () => show(item,
      h('div', { class: 'grow' },
        h('h2', {}, project.name),
        project.problem ? h('p', { class: 'warn' }, project.problem) : h('p', { class: 'path' }, project.dir),
        h('p', { class: 'quiet' },
          project.aliases.length ? t('Можно сказать: ', 'You can say: ') + project.aliases.join(', ') : t('Других имён нет', 'No other names'),
          project.lastUsed && ' · ' + when(project.lastUsed))),
      h('div', { class: 'buttons' },
        !project.problem && h('button', { id: 'edit-' + project.id, onclick: edit }, t('Имена', 'Names')),
        h('button', { id: 'remove-' + project.id, onclick: act(remove) }, t('Убрать', 'Remove'))))
    const edit = () => {
      edited = project.id
      const done = () => { edited = undefined; load() }
      show(item, h('form', {
        class: 'grow', onsubmit: act(async (form) => {
          await api('POST', 'projects', { dir: project.dir, name: form.elements.name.value, aliases: names(form.elements.aliases.value) })
          done()
          notice(t('Сохранено', 'Saved'))
        }),
        onkeydown: (event) => { if (event.key === 'Escape') done() },
      },
      h('p', { class: 'path' }, project.dir),
      h('label', {}, t('Имя', 'Name'), h('input', { name: 'name', value: project.name, required: true, maxlength: 80 })),
      h('label', {}, t('Как ещё его называют, через запятую', 'What else it is called, with commas'),
        h('input', { name: 'aliases', value: project.aliases.join(', ') })),
      h('div', { class: 'buttons' },
        h('button', { class: 'main' }, t('Сохранить', 'Save')),
        h('button', { type: 'button', onclick: done }, t('Отмена', 'Cancel')))))
      item.querySelector('input').focus()
    }
    const remove = async () => {
      const sure = await ask(t(`Убрать «${project.name}»?`, `Remove “${project.name}”?`),
        t('Папка и её файлы останутся на месте.', 'The folder and its files stay where they are.'), t('Убрать', 'Remove'))
      if (!sure) return
      await api('DELETE', 'projects/' + project.id)
      await load()
    }
    view()
    return item
  }

  load()
  return {
    title: t('Проекты', 'Projects'),
    topics: ['projects'],
    update(topic) { if (topic === 'projects') load() },
    nodes: [
      h('h1', {}, t('Проекты', 'Projects')),
      h('p', { class: 'lead' }, t('Папки, в которых агенты работают сами. На всё остальное они спрашивают разрешения.',
        'Folders in which agents work on their own. They ask for anything else.')),
      list,
      h('form', {
        class: 'card', onsubmit: act(async (form) => {
          await api('POST', 'projects', { dir: form.elements.dir.value, name: form.elements.name.value, aliases: names(form.elements.aliases.value) })
          form.reset()
          await load()
          notice(t('Проект добавлен', 'Project added'))
        }),
      },
      h('h2', {}, t('Добавить проект', 'Add a project')),
      h('label', {}, t('Папка на этом компьютере', 'Folder on this computer'),
        h('input', { name: 'dir', required: true, placeholder: '/Users/anna/work/lighthouse', spellcheck: 'false', autocomplete: 'off' })),
      h('label', {}, t('Имя, можно пусто', 'Name, may stay empty'), h('input', { name: 'name', maxlength: 80, autocomplete: 'off' })),
      h('label', {}, t('Как ещё его называют, через запятую', 'What else it is called, with commas'),
        h('input', { name: 'aliases', placeholder: t('маяк, сайт маяка', 'beacon, the lighthouse site'), autocomplete: 'off' })),
      h('div', { class: 'buttons' }, h('button', { class: 'main' }, t('Добавить', 'Add')))),
    ],
  }
}
