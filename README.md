# App Video

Aplicacion web tipo Teleparty local con Vite, React, Go, WebSocket, Pion WebRTC y FFmpeg.

## Requisitos

- Go 1.26+
- Node.js 22+
- FFmpeg instalado o `FFMPEG_PATH` apuntando al binario. En esta maquina se usa `D:/ffmpeg/bin/ffmpeg.exe`.
- Puerto 8080 abierto en firewall/router si quieres entrar desde otra red
- TURN configurado si los usuarios estan en NAT restrictivo o red corporativa

## Ejecutar en desarrollo

Desde la raiz del proyecto:

```powershell
npm install
npm install --prefix frontend
npm run dev
```

Abre la app:

```txt
http://localhost:8080
```

Si quieres HMR de Vite por separado, usa `npm run dev:vite` y abre `http://localhost:5173`.

## Ejecutar en produccion local

```powershell
cd frontend
npm install
npm run build
cd ..
$env:VIDEO_DIR = ".\videos"
$env:PORT = "8080"
go run .\backend\cmd\server
```

Abre:

```txt
http://localhost:8080
```

## Videos

Coloca archivos en:

```txt
./videos
```

Extensiones aceptadas:

```txt
.mp4 .mkv .mov .webm .avi .m4v
```

## Variables de entorno

```txt
PORT=8080
PUBLIC_HOST=mi-ip-o-dominio:8080
VIDEO_DIR=./videos
STUN_URL=stun:stun.l.google.com:19302
TURN_URL=
TURN_USERNAME=
TURN_PASSWORD=
FFMPEG_PATH=ffmpeg
```

Si compartes fuera de tu red local, configura `PUBLIC_HOST` para que la sala genere una URL como:

```txt
http://TU_IP_PUBLICA:8080/r/abc1234
```

## Como probar

1. Copia un video a `./videos`.
2. Arranca backend y frontend.
3. Crea una sala desde la pantalla inicial.
4. Abre la URL de la sala en dos navegadores.
5. Pulsa play, pausa o mueve la barra de tiempo.
6. Verifica que ambos navegadores reciban el mismo estado.

## Notas tecnicas

- No usa VLC ni HLS.
- FFmpeg transcodifica a VP8 y Opus por RTP local.
- Go/Pion reenvia esos paquetes como WebRTC a los navegadores.
- El servidor mantiene el estado autoritativo de la sala en memoria.
- Al hacer seek o cambiar video, FFmpeg se reinicia desde el nuevo tiempo.
- STUN puede no bastar en redes restrictivas; usa TURN para produccion real.
