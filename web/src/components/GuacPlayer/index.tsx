import React, { useCallback, useEffect, useRef, useState } from 'react'
import { Button, Space, Slider, message } from 'antd'
import { PlayCircleOutlined, PauseCircleOutlined } from '@ant-design/icons'
import Guacamole from 'guacamole-common-js'

// GuacPlayer: .guac session recording playback (todo.md M3 D5).
// Guacamole.SessionRecording handles parsing and playback (internally builds
// PlaybackTunnel + Client, auto keyframe frame indexing, full play/pause/seek/getDisplay);
// this component only handles "mount Display + playback controls + lifecycle". Complementary
// to the .cast xterm player: terminal uses the open format (replayable without Guacamole), desktop the Guacamole format.

interface GuacPlayerProps {
  /** Recording content (.guac binary stream) */
  blob: Blob
  onError?: (message: string) => void
}

// parseGuacInstructions parses the .guac instruction stream (length-prefixed `len.val,...;`
// sequence, the standard Guacamole protocol format). Slices by JS character
// semantics — consistent with the official parser (instruction parsing); malformed streams throw (caught by the constructor try/catch).
function parseGuacInstructions(text: string): Array<{ opcode: string; args: string[] }> {
  const out: Array<{ opcode: string; args: string[] }> = []
  let i = 0
  while (i < text.length) {
    if (text[i] === ';') {
      i++
      continue
    }
    const elements: string[] = []
    while (i < text.length && text[i] !== ';') {
      const dot = text.indexOf('.', i)
      if (dot < 0) throw new Error('malformed guac stream')
      const len = parseInt(text.slice(i, dot), 10)
      if (Number.isNaN(len) || dot + 1 + len > text.length) throw new Error('malformed guac stream')
      elements.push(text.slice(dot + 1, dot + 1 + len))
      i = dot + 1 + len + 1 // value end + separator (',' or ';')
    }
    i++ // instruction-ending ';'
    if (elements.length > 0) out.push({ opcode: elements[0], args: elements.slice(1) })
  }
  return out
}

// makeBlobTunnel drives SessionRecording's tunnel branch with a Blob.
// Why not SessionRecording(blob) directly: in the guacamole-common-js 1.5.0 dist
// (both cjs/esm builds lack it) the Blob-argument branch misses the `recordingBlob = source` assignment,
// so parseBlob(undefined) always yields 0 frames (getDuration()=0, play() pauses immediately) — found in
// real-machine acceptance on 2026-09-30. The duck tunnel parses the blob into an instruction sequence
// injected via the base class receiveInstruction (SessionRecording hooks oninstruction at construction to
// receive frames; frame indexing/keyframe/seek/Display are all handled by the official implementation),
// and the CLOSED closing aligns with the official notifyLoaded semantics.
function makeBlobTunnel(blob: Blob): InstanceType<typeof Guacamole.Tunnel> {
  const tunnel = new Guacamole.Tunnel()
  tunnel.connect = () => {
    blob
      .text()
      .then((text) => {
        for (const ins of parseGuacInstructions(text)) {
          tunnel.receiveInstruction(ins.opcode, ins.args)
        }
        tunnel.setState(Guacamole.Tunnel.State.CLOSED)
      })
      .catch(() => tunnel.setState(Guacamole.Tunnel.State.CLOSED))
  }
  tunnel.disconnect = () => {}
  return tunnel
}

const GuacPlayer: React.FC<GuacPlayerProps> = ({ blob, onError }) => {
  const displayRef = useRef<HTMLDivElement>(null)
  const recRef = useRef<InstanceType<typeof Guacamole.SessionRecording> | null>(null)
  const [playing, setPlaying] = useState(false)
  const [duration, setDuration] = useState(0)
  const [position, setPosition] = useState(0)

  useEffect(() => {
    if (!displayRef.current) return
    let rec: InstanceType<typeof Guacamole.SessionRecording>
    try {
      rec = new Guacamole.SessionRecording(makeBlobTunnel(blob))
      rec.connect() // triggers the duck tunnel to inject the instruction stream (the Blob branch is broken upstream, see above)
    } catch (err) {
      const msg = err instanceof Error ? err.message : '录制解析失败'
      onError?.(msg)
      message.error(msg)
      return
    }
    recRef.current = rec

    rec.onplay = () => setPlaying(true)
    rec.onpause = () => setPlaying(false)
    rec.onseek = (pos) => setPosition(pos)
    rec.onerror = (status) => {
      setPlaying(false)
      const msg = status?.message || '录制回放失败'
      onError?.(msg)
      message.error(msg)
    }

    const displayElement = rec.getDisplay().getElement()
    displayRef.current.appendChild(displayElement)
    // duration is not set via setState inside the effect (set-state-in-effect):
    // SessionRecording's getDuration depends on asynchronously parsed frames and is
    // only reliable on first play; read it in the toggle handler, which also updates the Slider max
    return () => {
      rec.pause()
      rec.disconnect()
      displayElement.remove()
      recRef.current = null
    }
  }, [blob, onError])

  const toggle = useCallback(() => {
    const rec = recRef.current
    if (!rec) return
    if (rec.isPlaying()) {
      rec.pause()
    } else {
      rec.play()
      setDuration(rec.getDuration())
    }
  }, [])

  const seek = useCallback((v: number) => {
    recRef.current?.seek(v, () => setPosition(v))
  }, [])

  return (
    <div>
      <div ref={displayRef} style={{ background: '#000', minHeight: 240 }} />
      <Space style={{ marginTop: 8, width: '100%' }} direction="vertical">
        <Slider
          min={0}
          max={Math.max(duration, 1)}
          value={position}
          onChange={seek}
          tooltip={{ formatter: (v) => `${Math.round((v ?? 0) / 1000)}s` }}
        />
        <Space>
          <Button
            type="primary"
            icon={playing ? <PauseCircleOutlined /> : <PlayCircleOutlined />}
            onClick={toggle}
          >
            {playing ? '暂停' : '播放'}
          </Button>
          <span style={{ color: '#888' }}>
            {Math.round(position / 1000)}s / {Math.round(duration / 1000)}s
          </span>
        </Space>
      </Space>
    </div>
  )
}

export default GuacPlayer
