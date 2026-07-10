import { spawn, spawnSync } from 'node:child_process'

const commands = [
  ['backend', 'npm', ['run', 'dev:backend']],
  ['vite', 'npm', ['run', 'dev:vite']],
]

let shuttingDown = false

const children = commands.map(([name, cmd, args]) => {
  const child = spawn(cmd, args, { shell: true, stdio: 'inherit' })
  child.on('exit', (code) => {
    if (shuttingDown) return
    shuttingDown = true
    stopAll()
    process.exit(code ?? 0)
  })
  return { name, child }
})

function stopAll() {
  for (const { child } of children) {
    stopChildTree(child)
  }
}

function stopChildTree(child) {
  if (!child.pid || child.killed) return
  if (process.platform === 'win32') {
    spawnSync('taskkill', ['/pid', String(child.pid), '/t', '/f'], { stdio: 'ignore' })
    return
  }
  child.kill('SIGTERM')
}

process.on('SIGINT', () => {
  shuttingDown = true
  stopAll()
  process.exit(130)
})

process.on('SIGTERM', () => {
  shuttingDown = true
  stopAll()
  process.exit(143)
})
