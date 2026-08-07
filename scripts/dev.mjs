import { spawn, spawnSync } from 'node:child_process'
import { mkdirSync } from 'node:fs'
import { networkInterfaces } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const publicPort = 8080
const rootDir = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const backendBinary = join(rootDir, 'backend/bin', process.platform === 'win32' ? 'app-video-dev.exe' : 'app-video-dev')

mkdirSync(dirname(backendBinary), { recursive: true })
const backendBuild = spawnSync('go', ['build', '-o', backendBinary, './backend/cmd/server'], {
  cwd: rootDir,
  stdio: 'inherit',
  windowsHide: true,
})

if (backendBuild.error) {
  console.error(`No se pudo compilar el backend: ${backendBuild.error.message}`)
  process.exit(1)
}
if (backendBuild.status !== 0) process.exit(backendBuild.status ?? 1)

const commands = [
  {
    name: 'backend',
    command: backendBinary,
    args: [],
    cwd: rootDir,
    env: {
      ...process.env,
      PORT: '8081',
      PUBLIC_HOST: '',
      ALLOWED_ORIGINS: '',
      FFMPEG_PATH: 'D:/ffmpeg/bin/ffmpeg.exe',
    },
  },
  {
    name: 'vite',
    command: process.execPath,
    args: [join(rootDir, 'frontend/node_modules/vite/bin/vite.js'), '--host', '0.0.0.0', '--port', '8080', '--strictPort'],
    cwd: join(rootDir, 'frontend'),
    env: process.env,
  },
]

let shuttingDown = false

const children = commands.map(({ name, command, args, cwd, env }) => {
  const child = spawn(command, args, {
    cwd,
    env,
    shell: false,
    stdio: 'inherit',
    windowsHide: true,
  })
  child.on('error', (error) => {
    if (shuttingDown) return
    console.error(`No se pudo iniciar ${name}: ${error.message}`)
    shuttingDown = true
    stopAll()
    process.exit(1)
  })
  child.on('exit', (code) => {
    if (shuttingDown) return
    shuttingDown = true
    stopAll()
    process.exit(code ?? 0)
  })
  return { name, child }
})

void printAddresses()

async function printAddresses() {
  const addresses = Object.values(networkInterfaces())
    .flat()
    .filter((entry) => entry && entry.family === 'IPv4' && !entry.internal)
    .map((entry) => entry.address)

  const tailnet = addresses.find(isTailnetAddress)
  const lan = addresses.find((address) => !isTailnetAddress(address) && isPrivateAddress(address))
  const publicAddress = await detectPublicAddress()

  console.log('\nDirecciones de la app:')
  console.log(`  Local:    http://localhost:${publicPort}/`)
  if (lan) console.log(`  LAN:      http://${lan}:${publicPort}/`)
  if (tailnet) console.log(`  Tailnet:  http://${tailnet}:${publicPort}/`)
  if (publicAddress) console.log(`  Publica:  http://${publicAddress}:${publicPort}/`)
  else console.log('  Publica:  no se pudo detectar')
  console.log('')
}

async function detectPublicAddress() {
  try {
    const response = await fetch('https://api.ipify.org', {
      signal: AbortSignal.timeout(3000),
    })
    if (!response.ok) return ''
    return (await response.text()).trim()
  } catch {
    return ''
  }
}

function isTailnetAddress(address) {
  const [first, second] = address.split('.').map(Number)
  return first === 100 && second >= 64 && second <= 127
}

function isPrivateAddress(address) {
  const [first, second] = address.split('.').map(Number)
  return first === 10 || (first === 172 && second >= 16 && second <= 31) || (first === 192 && second === 168)
}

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
