# App Video

Aplicacion web tipo Teleparty para ver videos locales sincronizados en navegador.

La arquitectura actual usa reproduccion del navegador desde `/media`, WebSocket para estado/chat/sincronizacion y FFmpeg para duracion, miniaturas y conversion local de `.mkv` a MP4 compatible. No usa VLC, HLS ni WebRTC.

## Requisitos

- Go 1.26+
- Node.js 22+
- FFmpeg instalado o `FFMPEG_PATH` apuntando al binario. En esta maquina se usa `D:/ffmpeg/bin/ffmpeg.exe`.
- Videos compatibles directos: `.mp4`, `.webm`, `.m4v`
- Videos `.mkv` soportados mediante conversion/cache local con FFmpeg

## Instalacion

Desde la raiz del proyecto:

```powershell
npm install
npm install --prefix frontend
```

## Desarrollo

```powershell
npm run dev
```

Esto levanta:

- Vite con hot reload en `http://localhost:8080`
- Backend Go interno en `http://localhost:8081` (Vite lo expone mediante proxy)

En desarrollo abre:

```txt
http://localhost:8080
```

## Produccion local

```powershell
npm run start
```

Esto genera `frontend/dist` y sirve la app desde Go:

```txt
http://localhost:8080
```

## Comandos

```powershell
npm run dev       # backend + Vite
npm run build     # build frontend
npm run start     # build frontend + backend en 8080
npm test          # tests Go + lint/build frontend
```

Tambien puedes correr partes por separado:

```powershell
npm run dev:backend
npm run dev:vite
```

## Videos

Coloca tus videos en:

```txt
./videos
```

Formatos aceptados:

```txt
.mp4 .webm .m4v .mkv
```

Los `.mkv` se convierten automaticamente a MP4 la primera vez que se reproducen y se guardan en cache temporal del sistema. La primera carga puede tardar segun el tamano del archivo y la velocidad del equipo. `.avi` no se lista.

## Variables de entorno

```txt
PORT=8080
PUBLIC_HOST=mi-ip-o-dominio:8080
VIDEO_DIR=./videos
FFMPEG_PATH=ffmpeg
ALLOWED_ORIGINS=http://localhost:8080
ROOM_TTL=30m
```

Notas:

- `PUBLIC_HOST` controla el host del link compartido en produccion si quieres forzarlo manualmente. En desarrollo, `npm run dev` usa el origen desde el que abriste la app, por ejemplo `http://100.110.134.102:8080`.
- `ALLOWED_ORIGINS` es una lista separada por comas. Si esta vacia, se permiten localhost, LAN, Tailscale/CGNAT, el mismo host de la request y `PUBLIC_HOST` para desarrollo. Si la configuras, queda como lista estricta.
- `ROOM_TTL` elimina salas vacias despues del tiempo indicado.
- Cada sala usa un codigo aleatorio de 5 caracteres como acceso.

Ejemplo de link:

```txt
http://TU_IP_PUBLICA:8080/r/a7K2p
```

## Seguridad

La app esta pensada para uso local o LAN controlada. Si expones el puerto a internet:

- configura `PUBLIC_HOST`
- configura `ALLOWED_ORIGINS`
- abre solo el puerto necesario en firewall/router
- comparte el codigo de sala solo con las personas invitadas

## Como probar

1. Copia un `.mp4`, `.webm`, `.m4v` o `.mkv` a `./videos`.
2. Ejecuta `npm run dev`.
3. Abre `http://localhost:8080`.
4. Crea una sala.
5. Abre el link compartido en otro navegador.
6. Prueba play, pausa, seek, chat y reacciones.

## Verificacion

```powershell
go -C backend test ./...
npm run lint --prefix frontend
npm run build --prefix frontend
```
