import { useCallback, useEffect, useRef, useState } from 'react'
import type { CSSProperties, FormEvent, KeyboardEvent as ReactKeyboardEvent, PointerEvent as ReactPointerEvent } from 'react'
import './App.css'

type VideoFile = {
  id: string
  name: string
  size: number
  modTime: number
  duration: number
}

type RoomState = {
  roomId: string
  videoId: string
  isPlaying: boolean
  currentTime: number
  updatedAt: number
  updatedBy: string
  version: number
  lastEvent: string
  error?: string
  serverTime: number
}

type RoomUser = {
  id: string
  name: string
  offsetSeconds?: number
  syncStatus?: 'unknown' | 'synced' | 'drift'
}

type ChatMessage = {
  id: string
  userId: string
  name: string
  text: string
  sentAt: number
}

type RoomEvent = {
  id: string
  userId: string
  name: string
  action: string
  from: number
  position: number
  sentAt: number
}

type FloatingReaction = {
  id: string
  emoji: string
  left: number
  drift: number
  delay: number
  duration: number
}

type SeekHover = {
  time: number
  left: number
}

type StreamRequest = {
  videoId: string
  start: number
  revision: number
}

type ServerMessage =
  | { type: 'hello'; clientId: string; state: RoomState; videos: VideoFile[]; users: RoomUser[]; shareUrl: string; chat: ChatMessage[]; events: RoomEvent[] }
  | { type: 'state'; state: RoomState }
  | { type: 'error'; message: string }
  | { type: 'users'; users: RoomUser[] }
  | { type: 'chat'; message: ChatMessage }
  | { type: 'event'; event: RoomEvent }

type RoomDetails = {
  state: RoomState
  users: RoomUser[]
  shareUrl: string
}

type ConnectionStatus = 'idle' | 'connecting' | 'open' | 'reconnecting' | 'closed' | 'room-not-found'

const API_BASE = trimTrailingSlash(import.meta.env.VITE_API_BASE ?? '')
const WS_BASE = trimTrailingSlash(import.meta.env.VITE_WS_BASE ?? wsBaseFromApiBase(API_BASE))
const CHAT_EMOJIS = ['😀', '😂', '😍', '😮', '😢', '😡', '👍', '👏', '🙏', '🔥', '❤️', '💀', '👀', '🤔', '😎', '🍿', '🎬', '💯']
const REACTION_LIMIT = 40
const ROOM_NOT_FOUND_NOTICE = 'Sala no encontrada. Revisa el enlace o crea una nueva sala.'
const DISCONNECTED_NOTICE = 'Sin conexión con la sala. Espera la reconexión.'

function App() {
  const [path, setPath] = useState(window.location.pathname)

  useEffect(() => {
    const onPop = () => setPath(window.location.pathname)
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  }, [])

  const navigate = (next: string) => {
    window.history.pushState(null, '', next)
    setPath(window.location.pathname)
  }

  const roomId = path.match(/^\/(?:r|room)\/([^/]+)/)?.[1]
  return roomId ? <RoomPage roomId={roomId} /> : <HomePage onOpenRoom={navigate} />
}

function HomePage({ onOpenRoom }: { onOpenRoom: (roomLocation: string) => void }) {
  const [videos, setVideos] = useState<VideoFile[]>([])
  const [selected, setSelected] = useState('')
  const [status, setStatus] = useState('Cargando videos')
  const [busy, setBusy] = useState(false)

  const loadVideos = useCallback(async () => {
    try {
      const data = await api<{ videos: VideoFile[]; error?: string }>('/api/videos')
      setVideos(data.videos)
      setSelected((current) => current || data.videos[0]?.id || '')
      setStatus(data.error || `${data.videos.length} videos`)
    } catch (error) {
      setStatus(errorText(error))
    }
  }, [])

  useEffect(() => {
    loadVideos()
  }, [loadVideos])

  const createRoom = async () => {
    if (!selected) return
    setBusy(true)
    try {
      const data = await api<{ roomId: string; shareUrl?: string }>('/api/rooms', {
        method: 'POST',
        body: JSON.stringify({ videoId: selected }),
      })
      onOpenRoom(roomLocationFromShareUrl(data.shareUrl, data.roomId))
    } catch (error) {
      setStatus(errorText(error))
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="home-page">
      <section className="picker">
        <header>
          <h1>Videos</h1>
          <button type="button" onClick={loadVideos}>
            Refrescar
          </button>
        </header>
        <div className="video-list">
          {videos.map((video) => (
            <button
              aria-pressed={selected === video.id}
              className={selected === video.id ? 'video-row selected' : 'video-row'}
              key={video.id}
              type="button"
              onClick={() => setSelected(video.id)}
            >
              <span>{video.name}</span>
              <small>{formatClock(video.duration)}</small>
            </button>
          ))}
          {videos.length === 0 && <p>{status}</p>}
        </div>
        <button className="primary-button" type="button" disabled={!selected || busy} onClick={createRoom}>
          Crear sala
        </button>
      </section>
    </main>
  )
}

function RoomPage({ roomId }: { roomId: string }) {
  const [nameDraft, setNameDraft] = useState(() => localStorage.getItem('app-video-chat-name') || '')
  const [viewerName, setViewerName] = useState('')
  const [clientId, setClientId] = useState('')
  const [roomState, setRoomState] = useState<RoomState | null>(null)
  const [videos, setVideos] = useState<VideoFile[]>([])
  const [displayTime, setDisplayTime] = useState(0)
  const [dragTime, setDragTime] = useState<number | null>(null)
  const [seekHover, setSeekHover] = useState<SeekHover | null>(null)
  const [volume, setVolume] = useState(1)
  const [notice, setNotice] = useState('')
  const [mediaNotice, setMediaNotice] = useState('')
  const [users, setUsers] = useState<RoomUser[]>([])
  const [shareUrl, setShareUrl] = useState(window.location.href)
  const [chat, setChat] = useState<ChatMessage[]>([])
  const [events, setEvents] = useState<RoomEvent[]>([])
  const [chatText, setChatText] = useState('')
  const [reactions, setReactions] = useState<FloatingReaction[]>([])
  const [copied, setCopied] = useState(false)
  const [isFullscreen, setIsFullscreen] = useState(false)
  const [isPanelOpen, setIsPanelOpen] = useState(true)
  const [controlsVisible, setControlsVisible] = useState(true)
  const [connectionStatus, setConnectionStatus] = useState<ConnectionStatus>('idle')
  const [streamRequest, setStreamRequest] = useState<StreamRequest>({ videoId: '', start: 0, revision: 0 })

  const videoRef = useRef<HTMLVideoElement | null>(null)
  const watchAreaRef = useRef<HTMLDivElement | null>(null)
  const seekBarRef = useRef<HTMLDivElement | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const roomUnavailableRef = useRef(false)
  const serverOffsetRef = useRef(0)
  const chatListRef = useRef<HTMLDivElement | null>(null)
  const chatInputRef = useRef<HTMLInputElement | null>(null)
  const volumeRef = useRef(1)
  const controlsTimerRef = useRef<number | null>(null)
  const pointerSeekingRef = useRef(false)
  const fallbackFullscreenRef = useRef(false)
  const roomStateRef = useRef<RoomState | null>(null)
  const streamRequestRef = useRef<StreamRequest>({ videoId: '', start: 0, revision: 0 })

  const currentVideo = videos.find((video) => video.id === roomState?.videoId)
  const activeStream = streamRequest.videoId === roomState?.videoId ? streamRequest : { videoId: roomState?.videoId || '', start: 0, revision: 0 }
  const mediaPath = roomState?.videoId
    ? `/media/${encodeURIComponent(roomState.videoId)}${isMKVVideo(roomState.videoId) ? `?start=${activeStream.start}&stream=${activeStream.revision}` : ''}`
    : ''
  const mediaSrc = mediaPath ? apiUrl(roomScopedPath(mediaPath, roomId, true)) : undefined
  const duration = Math.max(currentVideo?.duration || videoRef.current?.duration || 0, displayTime, dragTime || 0, 1)
  const shownTime = dragTime ?? displayTime
  const visibleUsers = users.length > 0 ? users : clientId ? [{ id: clientId, name: viewerName }] : []
  const selfUser = visibleUsers.find((user) => user.id === clientId)
  const otherUsers = visibleUsers.filter((user) => user.id !== clientId)
  const isConnected = connectionStatus === 'open'

  const startMKVStream = useCallback((videoId: string, time: number, force = false) => {
    if (!isMKVVideo(videoId)) return
    const start = Math.max(0, Math.round(time * 10) / 10)
    const current = streamRequestRef.current
    if (!force && current.videoId === videoId && Math.abs(current.start - start) < 0.25) return

    const next = { videoId, start, revision: current.revision + 1 }
    streamRequestRef.current = next
    setStreamRequest(next)
  }, [])

  const absoluteVideoTime = useCallback((video: HTMLVideoElement) => {
    const videoId = roomStateRef.current?.videoId || ''
    const stream = streamRequestRef.current
    return isMKVVideo(videoId) && stream.videoId === videoId ? stream.start + video.currentTime : video.currentTime
  }, [])

  const markRoomNotFound = useCallback(() => {
    roomUnavailableRef.current = true
    setConnectionStatus('room-not-found')
    setNotice(ROOM_NOT_FOUND_NOTICE)
    wsRef.current?.close()
  }, [])

  const syncVideoToState = useCallback(
    (state: RoomState | null) => {
      const video = videoRef.current
      if (!video || !state) return

      const target = Math.max(0, effectiveTime(state, serverOffsetRef.current))
      const stream = streamRequestRef.current
      const streamedMKV = isMKVVideo(state.videoId) && stream.videoId === state.videoId
      const current = streamedMKV ? stream.start + video.currentTime : video.currentTime
      const localTarget = streamedMKV ? target - stream.start : clamp(target, 0, Math.max(video.duration || 0, 1))
      const drift = Math.abs(current - target)
      if (drift > syncSeekThreshold(state)) {
        if (streamedMKV && !canSeekStreamTo(video, localTarget)) {
          startMKVStream(state.videoId, target)
        } else {
          video.currentTime = Math.max(0, localTarget)
        }
      }

      video.volume = volumeRef.current
      video.muted = volumeRef.current === 0

      if (state.isPlaying) {
        void video.play().catch(() => setNotice('Pulsa Play para activar audio/video.'))
      } else {
        video.pause()
      }
    },
    [startMKVStream],
  )

  const correctPlaybackDrift = useCallback(() => {
    const video = videoRef.current
    if (!video || !roomState || dragTime !== null || !Number.isFinite(video.currentTime)) return

    const target = Math.max(0, effectiveTime(roomState, serverOffsetRef.current))
    const stream = streamRequestRef.current
    const streamedMKV = isMKVVideo(roomState.videoId) && stream.videoId === roomState.videoId
    const current = streamedMKV ? stream.start + video.currentTime : video.currentTime
    const localTarget = streamedMKV ? target - stream.start : clamp(target, 0, Math.max(video.duration || 0, 1))
    const drift = Math.abs(current - target)
    if (drift > syncSeekThreshold(roomState)) {
      if (streamedMKV && !canSeekStreamTo(video, localTarget)) {
        startMKVStream(roomState.videoId, target)
      } else {
        video.currentTime = Math.max(0, localTarget)
      }
      setDisplayTime(target)
    }
  }, [dragTime, roomState, startMKVStream])

  const applyState = useCallback(
    (state: RoomState) => {
      serverOffsetRef.current = Date.now() - state.serverTime
      const previous = roomStateRef.current
      const target = Math.max(0, effectiveTime(state, serverOffsetRef.current))
      if (isMKVVideo(state.videoId) && (previous?.videoId !== state.videoId || ((state.lastEvent === 'seek' || state.lastEvent === 'restart') && previous?.version !== state.version))) {
        startMKVStream(state.videoId, target)
      }
      roomStateRef.current = state
      setRoomState(state)
      setDisplayTime(target)
      setNotice(state.error || '')
      window.setTimeout(() => syncVideoToState(state), 0)
    },
    [startMKVStream, syncVideoToState],
  )

  const triggerEmojiReactions = useCallback((text: string) => {
    const emojis = extractReactionEmojis(text).slice(0, REACTION_LIMIT)
    if (emojis.length === 0) return

    const startedAt = Date.now()
    const next = emojis.map((emoji, index) => {
      const duration = 2500 + Math.round(Math.random() * 900)
      const delay = Math.min(index * 70, 900)
      return {
        id: `${startedAt}-${index}-${Math.random().toString(36).slice(2)}`,
        emoji,
        left: 12 + Math.random() * 76,
        drift: -46 + Math.random() * 92,
        delay,
        duration,
      }
    })

    setReactions((current) => [...current, ...next].slice(-90))
    window.setTimeout(() => {
      const ids = new Set(next.map((reaction) => reaction.id))
      setReactions((current) => current.filter((reaction) => !ids.has(reaction.id)))
    }, Math.max(...next.map((reaction) => reaction.delay + reaction.duration)) + 250)
  }, [])

  const showPlayerControls = useCallback(() => {
    setControlsVisible(true)
    if (controlsTimerRef.current) window.clearTimeout(controlsTimerRef.current)
    controlsTimerRef.current = window.setTimeout(() => {
      setControlsVisible(false)
      controlsTimerRef.current = null
    }, 5000)
  }, [])

  useEffect(() => {
    showPlayerControls()
    return () => {
      if (controlsTimerRef.current) window.clearTimeout(controlsTimerRef.current)
    }
  }, [showPlayerControls])

  useEffect(() => {
    setSeekHover(null)
  }, [mediaSrc])

  useEffect(() => {
    let disposed = false
    let reconnectTimer = 0
    let hasOpened = false
    if (!viewerName) return undefined
    roomUnavailableRef.current = false

    const connect = () => {
      if (disposed || roomUnavailableRef.current) return

      setConnectionStatus(hasOpened ? 'reconnecting' : 'connecting')
      const ws = new WebSocket(`${WS_BASE}/api/ws?room=${encodeURIComponent(roomId)}&name=${encodeURIComponent(viewerName)}`)
      wsRef.current = ws

      ws.onopen = () => {
        if (disposed || wsRef.current !== ws) return
        hasOpened = true
        setConnectionStatus('open')
      }

      ws.onmessage = (event) => {
        const msg = JSON.parse(event.data) as ServerMessage
        if (msg.type === 'error' && isRoomNotFoundMessage(msg.message)) {
          markRoomNotFound()
          return
        }
        if (msg.type === 'hello') {
          setClientId(msg.clientId)
          setVideos(msg.videos)
          setUsers(msg.users)
          setShareUrl(msg.shareUrl)
          setChat(msg.chat || [])
          setEvents(msg.events || [])
          applyState(msg.state)
        }
        if (msg.type === 'state') applyState(msg.state)
        if (msg.type === 'users') setUsers(msg.users)
        if (msg.type === 'chat') {
          setChat((current) => [...current, msg.message].slice(-80))
          triggerEmojiReactions(msg.message.text)
        }
        if (msg.type === 'event') setEvents((current) => [...current, msg.event].slice(-40))
        if (msg.type === 'error') setNotice(msg.message)
      }
      ws.onclose = () => {
        if (disposed || roomUnavailableRef.current || wsRef.current !== ws) return
        setConnectionStatus(hasOpened ? 'reconnecting' : 'closed')
        reconnectTimer = window.setTimeout(connect, 1200)
      }
      ws.onerror = () => {
        if (disposed || roomUnavailableRef.current || wsRef.current !== ws) return
        setConnectionStatus(hasOpened ? 'reconnecting' : 'closed')
        setNotice('Conexión perdida. Reintentando...')
      }
    }

    connect()

    return () => {
      disposed = true
      window.clearTimeout(reconnectTimer)
      wsRef.current?.close()
    }
  }, [applyState, markRoomNotFound, roomId, triggerEmojiReactions, viewerName])

  useEffect(() => {
    chatListRef.current?.scrollTo({ top: chatListRef.current.scrollHeight })
  }, [chat])

  useEffect(() => {
    if (!viewerName) return undefined
    let stopped = false
    let timer = 0

    const loadRoomDetails = async () => {
      if (stopped || roomUnavailableRef.current) return
      try {
        const details = await api<RoomDetails>(roomScopedPath(`/api/rooms/${encodeURIComponent(roomId)}`, roomId, false))
        setUsers(details.users)
        setShareUrl(details.shareUrl)
      } catch (error) {
        if (isTerminalRoomError(error)) {
          stopped = true
          window.clearInterval(timer)
          markRoomNotFound()
        }
      }
    }

    void loadRoomDetails()
    timer = window.setInterval(loadRoomDetails, 2000)
    return () => {
      stopped = true
      window.clearInterval(timer)
    }
  }, [markRoomNotFound, roomId, viewerName])

  useEffect(() => {
    const onFullscreenChange = () => {
      const active = currentFullscreenElement() === watchAreaRef.current
      if (active) {
        fallbackFullscreenRef.current = false
        setIsFullscreen(true)
        if (isTouchFullscreen()) setIsPanelOpen(false)
        return
      }
      if (!fallbackFullscreenRef.current) setIsFullscreen(false)
    }
    document.addEventListener('fullscreenchange', onFullscreenChange)
    document.addEventListener('webkitfullscreenchange', onFullscreenChange)
    return () => {
      document.removeEventListener('fullscreenchange', onFullscreenChange)
      document.removeEventListener('webkitfullscreenchange', onFullscreenChange)
    }
  }, [])

  useEffect(() => {
    if (!isFullscreen) return undefined

    const target = watchAreaRef.current
    const syncViewportHeight = () => {
      const height = window.visualViewport?.height || window.innerHeight
      target?.style.setProperty('--fullscreen-height', `${Math.round(height)}px`)
    }
    const onOrientationChange = () => {
      if (isTouchFullscreen()) setIsPanelOpen(false)
      window.setTimeout(syncViewportHeight, 100)
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || !fallbackFullscreenRef.current) return
      fallbackFullscreenRef.current = false
      setIsFullscreen(false)
    }

    document.documentElement.classList.add('app-fullscreen-active')
    syncViewportHeight()
    window.addEventListener('resize', syncViewportHeight)
    window.addEventListener('orientationchange', onOrientationChange)
    window.addEventListener('keydown', onKeyDown)
    window.visualViewport?.addEventListener('resize', syncViewportHeight)

    return () => {
      document.documentElement.classList.remove('app-fullscreen-active')
      target?.style.removeProperty('--fullscreen-height')
      window.removeEventListener('resize', syncViewportHeight)
      window.removeEventListener('orientationchange', onOrientationChange)
      window.removeEventListener('keydown', onKeyDown)
      window.visualViewport?.removeEventListener('resize', syncViewportHeight)
    }
  }, [isFullscreen])

  useEffect(() => {
    const video = videoRef.current
    volumeRef.current = volume
    if (!video) return
    video.volume = volume
    video.muted = volume === 0
  }, [volume])

  useEffect(() => {
    const timer = window.setInterval(() => {
      const video = videoRef.current
      if (!video || dragTime !== null) return
      setDisplayTime(absoluteVideoTime(video))
    }, 250)
    return () => window.clearInterval(timer)
  }, [absoluteVideoTime, dragTime])

  const sendControl = useCallback((action: string, time: number) => {
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      setNotice(connectionStatus === 'room-not-found' ? ROOM_NOT_FOUND_NOTICE : DISCONNECTED_NOTICE)
      return false
    }

    try {
      ws.send(JSON.stringify({ type: 'control', action, time }))
      return true
    } catch (error) {
      setNotice(errorText(error))
      return false
    }
  }, [connectionStatus])

  const sendSyncStatus = useCallback(() => {
    const ws = wsRef.current
    const video = videoRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN || !video || !Number.isFinite(video.currentTime)) return
    ws.send(JSON.stringify({ type: 'sync-status', time: absoluteVideoTime(video) }))
  }, [absoluteVideoTime])

  useEffect(() => {
    if (!viewerName || !mediaSrc) return undefined
    const reportAndCorrect = () => {
      correctPlaybackDrift()
      sendSyncStatus()
    }
    const firstReport = window.setTimeout(reportAndCorrect, 300)
    const timer = window.setInterval(reportAndCorrect, 1000)
    return () => {
      window.clearTimeout(firstReport)
      window.clearInterval(timer)
    }
  }, [correctPlaybackDrift, mediaSrc, sendSyncStatus, viewerName])

  const joinRoom = (event: FormEvent) => {
    event.preventDefault()
    const nextName = nameDraft.trim()
    if (!nextName) {
      setNotice('Ingresa tu nombre para entrar.')
      return
    }
    localStorage.setItem('app-video-chat-name', nextName)
    setViewerName(nextName)
    setNotice('')
  }

  const sendChat = (event: FormEvent) => {
    event.preventDefault()
    const text = chatText.trim()
    const ws = wsRef.current
    if (!text) return
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      setNotice(connectionStatus === 'room-not-found' ? ROOM_NOT_FOUND_NOTICE : DISCONNECTED_NOTICE)
      return
    }
    ws.send(JSON.stringify({ type: 'chat', text }))
    setChatText('')
  }

  const insertEmoji = (emoji: string) => {
    const input = chatInputRef.current
    const start = input?.selectionStart ?? chatText.length
    const end = input?.selectionEnd ?? chatText.length
    const nextText = `${chatText.slice(0, start)}${emoji}${chatText.slice(end)}`
    setChatText(nextText)
    window.requestAnimationFrame(() => {
      input?.focus()
      const cursor = start + emoji.length
      input?.setSelectionRange(cursor, cursor)
    })
  }

  const copyShareUrl = async () => {
    if (!shareUrl) {
      setNotice('El enlace todavía no está disponible.')
      return
    }

    try {
      await copyText(shareUrl)
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1200)
    } catch {
      setCopied(false)
      setNotice('No se pudo copiar el enlace. Mantén presionado el enlace para copiarlo.')
    }
  }

  const togglePlay = () => {
    const video = videoRef.current
    if (!video || !roomState) return
    const currentTime = absoluteVideoTime(video)

    if (roomState.isPlaying) {
      if (!sendControl('pause', currentTime)) return
      video.pause()
      setRoomState({ ...roomState, isPlaying: false, currentTime, serverTime: Date.now(), updatedAt: Date.now() })
      sendSyncStatus()
      return
    }

    if (!sendControl('play', currentTime)) return
    video.volume = volume
    video.muted = volume === 0
    void video.play().catch(() => setNotice('Pulsa Play otra vez para activar audio/video.'))
    setRoomState({ ...roomState, isPlaying: true, currentTime, serverTime: Date.now(), updatedAt: Date.now() })
    sendSyncStatus()
  }

  const commitSeek = (time: number) => {
    const video = videoRef.current
    const next = clamp(time, 0, duration)
    setDragTime(null)
    if (!sendControl('seek', next)) {
      setDisplayTime(video ? absoluteVideoTime(video) : displayTime)
      return
    }
    setDisplayTime(next)
    if (roomState?.videoId && isMKVVideo(roomState.videoId)) {
      video?.pause()
      startMKVStream(roomState.videoId, next, true)
    } else if (video) {
      video.currentTime = next
      window.setTimeout(sendSyncStatus, 0)
    }
  }

  const showSeekHover = (hover: SeekHover) => {
    setSeekHover(hover)
    showPlayerControls()
  }

  const hoverFromSeekBar = (clientX: number) => {
    const seekBar = seekBarRef.current
    return seekBar ? seekHoverFromRect(seekBar.getBoundingClientRect(), clientX, duration) : null
  }

  const hideSeekHover = () => {
    if (!pointerSeekingRef.current) setSeekHover(null)
  }

  const startSeekDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    event.preventDefault()
    event.stopPropagation()
    const hover = hoverFromSeekBar(event.clientX)
    if (!hover) return

    pointerSeekingRef.current = true
    event.currentTarget.setPointerCapture(event.pointerId)
    setDragTime(hover.time)
    showSeekHover(hover)
  }

  const moveSeekHover = (event: ReactPointerEvent<HTMLDivElement>) => {
    event.stopPropagation()
    const hover = hoverFromSeekBar(event.clientX)
    if (!hover) return
    if (pointerSeekingRef.current) setDragTime(hover.time)
    showSeekHover(hover)
  }

  const finishSeekDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    if (!pointerSeekingRef.current) return
    event.stopPropagation()

    const hover = hoverFromSeekBar(event.clientX)
    pointerSeekingRef.current = false
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId)
    }
    if (!hover) {
      setDragTime(null)
      return
    }

    showSeekHover(hover)
    commitSeek(hover.time)
  }

  const cancelSeekDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    pointerSeekingRef.current = false
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId)
    }
    setDragTime(null)
    hideSeekHover()
  }

  const handleSeekKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    let next: number | null = null
    if (event.key === 'ArrowLeft') next = shownTime - 5
    if (event.key === 'ArrowRight') next = shownTime + 5
    if (event.key === 'Home') next = 0
    if (event.key === 'End') next = duration
    if (next === null) return

    event.preventDefault()
    commitSeek(clamp(next, 0, duration))
  }

  const toggleFullscreen = async () => {
    const target = watchAreaRef.current
    if (!target) return

    try {
      if (currentFullscreenElement()) {
        await exitDocumentFullscreen()
        return
      }
      if (isFullscreen) {
        fallbackFullscreenRef.current = false
        setIsFullscreen(false)
        return
      }

      if (isTouchFullscreen()) setIsPanelOpen(false)
      if (await requestElementFullscreen(target)) return

      fallbackFullscreenRef.current = true
      setIsFullscreen(true)
      setNotice('')
    } catch {
      fallbackFullscreenRef.current = true
      setIsFullscreen(true)
      setNotice('')
    }
  }

  if (!viewerName) {
    return (
      <main className="join-page">
        <form className="join-form" onSubmit={joinRoom}>
          <label>
            Nombre para el chat
            <input autoFocus value={nameDraft} onChange={(event) => setNameDraft(event.target.value)} />
          </label>
          <button className="primary-button" type="submit">
            Entrar
          </button>
          {notice && <p className="notice">{notice}</p>}
        </form>
      </main>
    )
  }

  return (
    <main className="player-page">
      <div className={`watch-area ${isFullscreen ? 'is-fullscreen' : ''} ${isFullscreen && !isPanelOpen ? 'panel-collapsed' : ''}`} ref={watchAreaRef}>
        <div className="player-main">
          <div
            className={`video-stage ${controlsVisible || dragTime !== null || seekHover ? 'controls-visible' : 'controls-hidden'}`}
            onFocusCapture={showPlayerControls}
            onPointerDown={showPlayerControls}
            onPointerLeave={hideSeekHover}
            onPointerMove={showPlayerControls}
          >
            <video
              ref={videoRef}
              playsInline
              preload="auto"
              src={mediaSrc}
              onCanPlay={() => setMediaNotice('')}
              onError={(event) => setMediaNotice(mediaErrorText(event.currentTarget.error))}
              onLoadStart={() => setMediaNotice('Preparando video...')}
              onLoadedMetadata={() => syncVideoToState(roomState)}
              onPlaying={() => setMediaNotice('')}
              onTimeUpdate={(event) => {
                if (dragTime === null) setDisplayTime(absoluteVideoTime(event.currentTarget))
              }}
              onWaiting={() => setMediaNotice('Cargando video...')}
            />
            {mediaNotice && <div className="media-status" role="status">{mediaNotice}</div>}
            <div className="reaction-layer" aria-hidden="true">
              {reactions.map((reaction) => (
                <span
                  className="floating-reaction"
                  key={reaction.id}
                  style={
                    {
                      '--reaction-delay': `${reaction.delay}ms`,
                      '--reaction-drift': `${reaction.drift}px`,
                      '--reaction-duration': `${reaction.duration}ms`,
                      left: `${reaction.left}%`,
                    } as CSSProperties
                  }
                >
                  {reaction.emoji}
                </span>
              ))}
            </div>

            <section className="player-controls">
              <div className="seek-row">
                {roomState?.videoId && seekHover && (
                  <div
                    className="seek-preview is-visible"
                    aria-hidden="true"
                    style={{ '--preview-left': `${seekHover.left}%` } as CSSProperties}
                  >
                    <img src={previewFrameUrl(roomState.videoId, seekHover.time, currentVideo?.modTime || 0, roomId)} alt="" draggable={false} />
                    <time>{formatClock(seekHover.time)}</time>
                  </div>
                )}
                <div
                  ref={seekBarRef}
                  aria-label="Tiempo"
                  aria-valuemax={Math.floor(duration)}
                  aria-valuemin={0}
                  aria-valuenow={Math.floor(shownTime)}
                  aria-valuetext={`${formatClock(shownTime)} de ${formatClock(duration)}`}
                  aria-disabled={!isConnected}
                  className="seek-bar"
                  role="slider"
                  tabIndex={0}
                  onKeyDown={handleSeekKeyDown}
                  onPointerCancel={cancelSeekDrag}
                  onPointerDown={startSeekDrag}
                  onPointerEnter={moveSeekHover}
                  onPointerLeave={hideSeekHover}
                  onPointerMove={moveSeekHover}
                  onPointerUp={finishSeekDrag}
                >
                  <div className="seek-track">
                    <div className="seek-fill" style={{ width: `${Math.min(100, Math.max(0, (shownTime / duration) * 100))}%` }} />
                  </div>
                </div>
              </div>
              <div className="controls-row">
                <div className="control-left">
                  <button
                    className="control-button play-button"
                    type="button"
                    aria-label={roomState?.isPlaying ? 'Pausar' : 'Reproducir'}
                    disabled={!isConnected}
                    onClick={togglePlay}
                  >
                    {roomState?.isPlaying ? <PauseIcon /> : <PlayIcon />}
                  </button>
                  <div className="time-display">
                    <time>{formatClock(shownTime)}</time>
                    <span>/</span>
                    <time>{formatClock(duration)}</time>
                  </div>
                </div>

                <div className="control-spacer" />

                <div className="control-right">
                  <div className="volume-control">
                    <span className="volume-icon" aria-hidden="true">
                      <VolumeIcon />
                    </span>
                    <input
                      aria-label="Volumen"
                      className="volume-range"
                      max={1}
                      min={0}
                      step={0.01}
                      type="range"
                      value={volume}
                      style={{ '--volume-progress': `${Math.round(volume * 100)}%` } as CSSProperties}
                      onChange={(event) => setVolume(Number(event.target.value))}
                    />
                  </div>
                  <button className="control-button fullscreen-button" type="button" aria-label={isFullscreen ? 'Salir de pantalla completa' : 'Pantalla completa'} onClick={toggleFullscreen}>
                    {isFullscreen ? <ExitFullscreenIcon /> : <FullscreenIcon />}
                  </button>
                  <button className="control-button panel-toggle-button" type="button" aria-label={isPanelOpen ? 'Cerrar panel' : 'Abrir panel'} onClick={() => setIsPanelOpen((open) => !open)}>
                    <PanelIcon />
                  </button>
                </div>
              </div>
            </section>
          </div>

          {notice && <p className="notice">{notice}</p>}
        </div>

        <button className="panel-backdrop" type="button" aria-label="Cerrar panel" onClick={() => setIsPanelOpen(false)} />

        <aside className="share-panel">
          <button className="mobile-panel-close" type="button" aria-label="Cerrar panel" onClick={() => setIsPanelOpen(false)}>
            <CloseIcon />
          </button>
          <div className="room-card">
            <div className="viewer-count">
              <span>
                <strong>{visibleUsers.length}</strong> viendo
              </span>
              <div className={`connection-status ${connectionStatus}`} role="status">
                {connectionStatusLabel(connectionStatus)}
              </div>
            </div>

            <div className="viewer-person viewer-self">
              <div className="viewer-name">
                <b title={selfUser?.name || viewerName}>{selfUser?.name || viewerName}</b>
                <span className="self-tag">(tú)</span>
              </div>
              <SyncIndicator user={selfUser} />
            </div>

            {otherUsers.length > 0 && (
              <div className="viewer-list">
                {otherUsers.map((user) => (
                  <div className="viewer-person" key={user.id}>
                    <b title={user.name}>{user.name}</b>
                    <SyncIndicator user={user} />
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="share-card">
            <code className="share-url" title={shareUrl}>
              {displayShareUrl(shareUrl)}
            </code>
            <button type="button" onClick={copyShareUrl}>
              {copied ? 'Listo' : 'Copiar'}
            </button>
          </div>

          <div className="events-panel">
            {events.length > 0 ? (
              <>
                <div className="events-title">Actividad</div>
                {events.slice(-2).reverse().map((event) => (
                  <div className="event-row" key={event.id}>
                    <span>{eventText(event)}</span>
                    <code>{formatClock(event.position)}</code>
                  </div>
                ))}
              </>
            ) : (
              <p>Sin actividad</p>
            )}
          </div>

          <div className="chat-panel">
            <div className="chat-list" ref={chatListRef} aria-live="polite">
              {chat.length === 0 && <div className="chat-empty">Sin mensajes</div>}
              {chat.map((message, index) => {
                const isOwn = message.userId === clientId
                const repeatsAuthor = chat[index - 1]?.userId === message.userId
                return (
                  <article className={`${isOwn ? 'chat-message own' : 'chat-message'} ${repeatsAuthor ? 'stacked' : ''}`} key={message.id}>
                    {!repeatsAuthor && (
                      <div className="chat-meta">
                        <b title={isOwn ? viewerName : message.name}>{isOwn ? 'Tú' : message.name}</b>
                        <span>#{shortId(message.userId)}</span>
                        <time dateTime={new Date(message.sentAt).toISOString()}>{formatMessageTime(message.sentAt)}</time>
                      </div>
                    )}
                    <p>{message.text}</p>
                  </article>
                )
              })}
            </div>
            <div className="chat-composer">
              <div className="emoji-picker" aria-label="Emojis">
                {CHAT_EMOJIS.map((emoji) => (
                  <button className="emoji-option" type="button" key={emoji} aria-label={`Agregar emoji ${emoji}`} onClick={() => insertEmoji(emoji)}>
                    {emoji}
                  </button>
                ))}
              </div>
              <form className="chat-form" onSubmit={sendChat}>
                <input
                  ref={chatInputRef}
                  aria-label="Mensaje"
                  autoComplete="off"
                  maxLength={500}
                  placeholder="Mensaje"
                  value={chatText}
                  onChange={(event) => setChatText(event.target.value)}
                />
                <button className="send-button" type="submit" aria-label="Enviar mensaje" disabled={!chatText.trim() || !isConnected}>
                  <SendIcon />
                </button>
              </form>
            </div>
          </div>
        </aside>
      </div>
    </main>
  )
}

function PlayIcon() {
  return (
    <svg aria-hidden="true" fill="currentColor" height="18" viewBox="0 0 24 24" width="18">
      <path d="M8 5.5v13l10-6.5-10-6.5Z" />
    </svg>
  )
}

function PauseIcon() {
  return (
    <svg aria-hidden="true" fill="currentColor" height="18" viewBox="0 0 24 24" width="18">
      <path d="M7 5h4v14H7V5Zm6 0h4v14h-4V5Z" />
    </svg>
  )
}

function VolumeIcon() {
  return (
    <svg aria-hidden="true" fill="none" height="18" viewBox="0 0 24 24" width="18">
      <path d="M4 9v6h4l5 4V5L8 9H4Z" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2" />
      <path d="M16 9.5a4 4 0 0 1 0 5" stroke="currentColor" strokeLinecap="round" strokeWidth="2" />
      <path d="M18.5 7a8 8 0 0 1 0 10" stroke="currentColor" strokeLinecap="round" strokeWidth="2" />
    </svg>
  )
}

function FullscreenIcon() {
  return (
    <svg aria-hidden="true" fill="none" height="18" viewBox="0 0 24 24" width="18">
      <path d="M8 4H4v4M16 4h4v4M20 16v4h-4M4 16v4h4" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2" />
    </svg>
  )
}

function ExitFullscreenIcon() {
  return (
    <svg aria-hidden="true" fill="none" height="18" viewBox="0 0 24 24" width="18">
      <path d="M9 4v5H4M15 4v5h5M20 15h-5v5M4 15h5v5" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2" />
    </svg>
  )
}

function PanelIcon() {
  return (
    <svg aria-hidden="true" fill="none" height="18" viewBox="0 0 24 24" width="18">
      <path d="M4 5h16v14H4V5Z" stroke="currentColor" strokeLinejoin="round" strokeWidth="2" />
      <path d="M15 5v14" stroke="currentColor" strokeLinecap="round" strokeWidth="2" />
    </svg>
  )
}

function CloseIcon() {
  return (
    <svg aria-hidden="true" fill="none" height="18" viewBox="0 0 24 24" width="18">
      <path d="M6 6l12 12M18 6 6 18" stroke="currentColor" strokeLinecap="round" strokeWidth="2" />
    </svg>
  )
}

function SendIcon() {
  return (
    <svg aria-hidden="true" fill="none" height="18" viewBox="0 0 24 24" width="18">
      <path d="m4 12 16-8-5 16-3-7-8-1Z" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2" />
      <path d="m12 13 8-9" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2" />
    </svg>
  )
}

function SyncIndicator({ user }: { user?: RoomUser }) {
  const state = syncIndicatorState(user)
  return (
    <span className={`sync-indicator ${state.className}`} title={state.title}>
      {state.label}
    </span>
  )
}

class ApiError extends Error {
  status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

async function api<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers)
  if (init.body != null && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }

  const response = await fetch(apiUrl(path), {
    ...init,
    headers,
  })
  if (!response.ok) throw new ApiError(response.status, (await response.text()) || response.statusText)
  return response.json() as Promise<T>
}

async function copyText(text: string) {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text)
      return
    } catch {
      // HTTP origins and browser permissions can block the Clipboard API.
    }
  }

  const textarea = document.createElement('textarea')
  textarea.value = text
  textarea.readOnly = true
  textarea.style.position = 'fixed'
  textarea.style.inset = '0 auto auto 0'
  textarea.style.width = '1px'
  textarea.style.height = '1px'
  textarea.style.padding = '0'
  textarea.style.border = '0'
  textarea.style.opacity = '0'
  textarea.style.pointerEvents = 'none'
  document.body.appendChild(textarea)

  textarea.focus({ preventScroll: true })
  textarea.select()
  textarea.setSelectionRange(0, text.length)
  const copied = document.execCommand('copy')
  textarea.remove()

  if (!copied) throw new Error('copy command failed')
}

function apiUrl(path: string) {
  return `${API_BASE}${path}`
}

function roomLocationFromShareUrl(shareUrl: string | undefined, roomId: string) {
  if (!shareUrl) return `/r/${roomId}`
  try {
    const url = new URL(shareUrl, window.location.origin)
    return url.pathname
  } catch {
    return `/r/${roomId}`
  }
}

function displayShareUrl(value: string) {
  try {
    const url = new URL(value, window.location.origin)
    return `${url.host}${url.pathname}`
  } catch {
    return value.replace(/^https?:\/\//, '')
  }
}

type WebkitFullscreenDocument = Document & {
  webkitExitFullscreen?: () => Promise<void> | void
  webkitFullscreenElement?: Element | null
}

type WebkitFullscreenElement = HTMLElement & {
  webkitRequestFullscreen?: () => Promise<void> | void
}

function currentFullscreenElement() {
  const webkitDocument = document as WebkitFullscreenDocument
  return document.fullscreenElement || webkitDocument.webkitFullscreenElement || null
}

async function requestElementFullscreen(element: HTMLElement) {
  if (element.requestFullscreen) {
    try {
      await element.requestFullscreen()
      return true
    } catch {
      // Safari can expose the standard method while only its prefixed method works.
    }
  }

  const requestWebkitFullscreen = (element as WebkitFullscreenElement).webkitRequestFullscreen
  if (!requestWebkitFullscreen) return false
  await requestWebkitFullscreen.call(element)
  return true
}

async function exitDocumentFullscreen() {
  const webkitDocument = document as WebkitFullscreenDocument
  if (document.fullscreenElement && document.exitFullscreen) {
    await document.exitFullscreen()
    return
  }
  await webkitDocument.webkitExitFullscreen?.call(document)
}

function isTouchFullscreen() {
  return window.matchMedia('(max-width: 720px), (max-width: 920px) and (hover: none) and (pointer: coarse)').matches
}

function roomScopedPath(path: string, roomId: string, includeRoom: boolean) {
  const url = new URL(path, window.location.origin)
  if (includeRoom) url.searchParams.set('room', roomId)
  return `${url.pathname}${url.search}`
}

function trimTrailingSlash(value: string) {
  return value.replace(/\/+$/, '')
}

function wsBaseFromApiBase(apiBase: string) {
  const url = new URL(apiBase || '/', window.location.origin)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  return url.toString()
}

function syncSeekThreshold(state: RoomState) {
  return state.isPlaying ? 0.75 : 0.15
}

function effectiveTime(state: RoomState, clientMinusServerMs: number) {
  if (!state.isPlaying) return state.currentTime
  const serverNow = Date.now() - clientMinusServerMs
  return Math.max(0, state.currentTime + (serverNow - state.updatedAt) / 1000)
}

function formatClock(seconds: number) {
  const total = Math.max(0, Math.floor(seconds || 0))
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`
}

function pad(value: number) {
  return value.toString().padStart(2, '0')
}

function clamp(value: number, min: number, max: number) {
  return Math.min(max, Math.max(min, value))
}

function seekHoverFromRect(rect: DOMRect, clientX: number, duration: number): SeekHover {
  const ratio = rect.width > 0 ? clamp((clientX - rect.left) / rect.width, 0, 1) : 0
  return {
    time: ratio * Math.max(duration, 1),
    left: clamp(ratio * 100, 7, 93),
  }
}

function isMKVVideo(videoId: string) {
  return videoId.toLowerCase().endsWith('.mkv')
}

function canSeekStreamTo(video: HTMLVideoElement, time: number) {
  if (time < 0) return false
  if (Math.abs(video.currentTime - time) <= 10) return true
  for (let index = 0; index < video.buffered.length; index += 1) {
    if (time >= video.buffered.start(index) && time <= video.buffered.end(index)) return true
  }
  return false
}

function previewFrameUrl(videoId: string, time: number, version: number, roomId: string) {
  const second = Math.max(0, Math.floor(time))
  return apiUrl(roomScopedPath(`/api/preview-frame/${encodeURIComponent(videoId)}?t=${second}&v=${version}`, roomId, true))
}

function shortId(id: string) {
  return id ? id.slice(0, 6) : '...'
}

function connectionStatusLabel(status: ConnectionStatus) {
  const labels: Record<ConnectionStatus, string> = {
    idle: 'Sin conectar',
    connecting: 'Conectando',
    open: 'Conectado',
    reconnecting: 'Reconectando',
    closed: 'Sin conexión',
    'room-not-found': 'Sala no encontrada',
  }
  return labels[status]
}

function syncIndicatorState(user?: RoomUser) {
  if (!user || !user.syncStatus || user.syncStatus === 'unknown') {
    return { label: '--', className: 'unknown', title: 'Sin medición de sincronización todavía' }
  }
  if (user.syncStatus === 'synced') {
    return { label: 'Sync', className: 'synced', title: 'Sincronizado con la sala' }
  }

  const offset = user.offsetSeconds || 0
  const ahead = offset > 0
  const value = Math.abs(offset).toFixed(1)
  return {
    label: `${ahead ? '+' : '-'}${value}s`,
    className: 'drift',
    title: ahead ? `${value}s adelantado frente a la sala` : `${value}s atrasado frente a la sala`,
  }
}

function isTerminalRoomError(error: unknown) {
  return error instanceof ApiError && (error.status === 403 || (error.status === 404 && isRoomNotFoundMessage(error.message)))
}

function isRoomNotFoundMessage(message: string) {
  return /room not found|sala no encontrada/i.test(message)
}

function extractReactionEmojis(text: string) {
  const emojiPattern =
    /[\u{1F1E6}-\u{1F1FF}]{2}|\p{Extended_Pictographic}(?:\uFE0F|\uFE0E)?(?:[\u{1F3FB}-\u{1F3FF}])?(?:\u200D\p{Extended_Pictographic}(?:\uFE0F|\uFE0E)?(?:[\u{1F3FB}-\u{1F3FF}])?)*/gu
  return Array.from(text.matchAll(emojiPattern), (match) => match[0])
}

function formatMessageTime(timestamp: number) {
  return new Date(timestamp).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
}

function eventText(event: RoomEvent) {
  if (event.action === 'seek') {
    const direction = event.position >= event.from ? 'se adelantó' : 'retrocedió'
    return `${event.name} ${direction}`
  }

  const actionText: Record<string, string> = {
    play: 'puso play',
    pause: 'puso pausa',
    restart: 'reinició',
    changeVideo: 'cambió el video',
  }
  return `${event.name} ${actionText[event.action] || event.action}`
}

function errorText(error: unknown) {
  return error instanceof Error ? error.message : String(error)
}

function mediaErrorText(error: MediaError | null) {
  if (!error) return 'No se pudo cargar el video.'
  if (error.code === MediaError.MEDIA_ERR_DECODE) return 'El navegador no pudo decodificar este video.'
  if (error.code === MediaError.MEDIA_ERR_SRC_NOT_SUPPORTED) return 'El formato del video no es compatible.'
  return 'No se pudo cargar el video.'
}

export default App
