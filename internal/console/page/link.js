import { getLang, t } from './dom.js'

// api asks the console for things that are not on the link.
export async function api(method, path, body) {
  let response
  try {
    response = await fetch('/console/api/' + path, { method, body: body && JSON.stringify(body) })
  } catch {
    throw new Error(t('VEQRI не отвечает', 'VEQRI does not answer'))
  }
  const answer = await response.json().catch(() => ({}))
  if (response.ok) return answer
  if (response.status === 401) document.dispatchEvent(new Event('signedout'))
  throw new Error(answer.message ?? response.statusText)
}

const subprotocol = 'veqri.v2'
const replaced = 4409
const patience = 30000

// The link is the same WebSocket that the glasses use; docs/PROTOCOL.md
// describes it. An unanswered request is sent again under its id after a
// reconnect, so nothing happens twice.
class Link {
  state = 'connecting' // 'online', 'elsewhere'
  #socket
  #topics = []
  #values = new Map()
  #waiting = new Map()
  #listener = () => {}
  #failures = 0

  async open() {
    this.#state('connecting')
    try {
      const { token } = await api('POST', 'link')
      const socket = new WebSocket(`ws://${location.host}/v1/link`, [subprotocol, 'veqri.auth.' + token])
      this.#socket = socket
      socket.onopen = () => this.#hello()
      socket.onmessage = ({ data }) => this.#receive(JSON.parse(data))
      socket.onclose = ({ code }) => {
        if (this.#socket !== socket) return
        if (code === replaced) this.#state('elsewhere')
        else this.#later()
      }
    } catch {
      this.#later()
    }
  }

  // watch names the topics of the current page and who is told about them.
  watch(topics, listener) {
    this.#topics = topics
    this.#listener = listener
    for (const name of [...this.#values.keys()]) if (!topics.includes(name)) this.#values.delete(name)
    if (this.state === 'online') this.request('topics.watch', { topics }, false).catch(() => {})
  }

  value(topic) {
    return this.#values.get(topic)?.body
  }

  // again: ask once more after a reconnect.
  request(op, body = {}, again = true) {
    return new Promise((resolve, reject) => {
      const id = crypto.randomUUID()
      const timer = setTimeout(() => {
        this.#waiting.delete(id)
        reject(new Error(t('Нет ответа', 'No answer')))
      }, patience)
      const frame = JSON.stringify({ id, op, body })
      this.#waiting.set(id, { frame, again, resolve, reject, timer })
      if (this.state === 'online') this.#socket.send(frame)
    })
  }

  #hello() {
    const unanswered = [...this.#waiting.values()]
    this.#values.clear() // revisions start again with a new run of the core
    this.state = 'online'
    this.request('hello', {
      protocol: 2, role: 'console', app: 'console', lang: getLang(),
      tz: Intl.DateTimeFormat().resolvedOptions().timeZone, topics: this.#topics,
    }, false).then(() => {
      this.#failures = 0
      for (const { frame } of unanswered) this.#socket.send(frame)
      this.#state('online')
    }, () => this.#socket.close())
  }

  #receive(message) {
    if (message.re) {
      const waiting = this.#waiting.get(message.re)
      if (!waiting) return
      this.#waiting.delete(message.re)
      clearTimeout(waiting.timer)
      if (message.ok) waiting.resolve(message.body)
      else waiting.reject(new Error(message.error.message))
    } else if (message.topic) {
      const known = this.#values.get(message.topic)
      if (known && known.rev >= message.rev) return
      this.#values.set(message.topic, message)
      this.#listener(message.topic, message.body)
    }
  }

  #later() {
    for (const [id, { again, reject, timer }] of this.#waiting) {
      if (again) continue
      this.#waiting.delete(id)
      clearTimeout(timer)
      reject(new Error(t('Связь прервалась', 'The connection was lost')))
    }
    this.#state('connecting')
    this.#failures++
    setTimeout(() => this.open(), Math.min(250 * 2 ** this.#failures, 5000))
  }

  #state(state) {
    this.state = state
    document.dispatchEvent(new Event('linkstate'))
  }
}

export const link = new Link()
