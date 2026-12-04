import React, { useCallback, useEffect, useRef, useState } from 'react'
import { Modal, Form, Input, Checkbox, message, Alert, Button, Space } from 'antd'
import { SoundOutlined, AudioMutedOutlined } from '@ant-design/icons'
import RemoteToolbar, { type ConnectionState } from '../RemoteToolbar'
import Guacamole from 'guacamole-common-js'
import { useConnectionTimeout } from '@/hooks/useConnectionTimeout'
import {
  createRemoteTicket,
  listVaultCredentials,
  saveVaultCredential,
  deleteVaultCredential,
  hasVaultToken,
  type RemoteProtocol,
  type VaultCredentialMeta,
} from '@/services/remote'
import VaultVerifyModal from '../VaultVerifyModal'
import { getRecentDesktopConfig, saveDesktopConfig } from '@/services/desktop'

// Guacamole desktop Modal (docs/remote-desktop-guacamole-design.md phase 1, block 3)
// guacamole-common-js handles rendering/input/clipboard/keep-alive (ping); this component only handles
// "request ticket → build tunnel → lifecycle". Credentials are placed by the server into the connect instruction (carried
// by the ticket), zero credentials on the browser side; tunnel-internal control instructions are terminated by the Go gateway (see D3).

const CONNECTION_TIMEOUT = 30000 // error out if not connected within 30s

// Debounce for SSH size sync (see the "SSH terminal size sync" effect below): dragging the window/toggling fullscreen
// fires a burst of resize events; after debouncing only the last size is sent, avoiding guacd recomputing columns/rows repeatedly
const RESIZE_DEBOUNCE_MS = 150

type GuacState = 'disconnected' | 'connecting' | 'connected'

interface GuacamoleModalProps {
  visible: boolean
  onClose: () => void
  agentId: string
  host: string
  port: number
  protocol: 'rdp' | 'vnc' | 'ssh'
  title?: string
}

const GuacamoleModal: React.FC<GuacamoleModalProps> = ({
  visible,
  onClose,
  agentId,
  host,
  port,
  protocol,
  title,
}) => {
  const [showCredentials, setShowCredentials] = useState(true)
  // Vault state: savedCred = the saved credential for the current target (null = never saved);
  // credMode = saved (one-click connect) / manual (expanded form);
  // pendingVault = the action to resume after second-factor verification succeeds (save and connect / delete saved)
  const [savedCred, setSavedCred] = useState<VaultCredentialMeta | null>(null)
  const [credMode, setCredMode] = useState<'saved' | 'manual'>('manual')
  const [vaultVerifyVisible, setVaultVerifyVisible] = useState(false)
  const pendingVaultAction = useRef<'save-connect' | 'delete' | null>(null)
  const pendingFormValues = useRef<Record<string, string> | null>(null)
  const [state, setState] = useState<GuacState>('disconnected')
  const [isFullscreen, setIsFullscreen] = useState(false)
  const [resolution, setResolution] = useState('1280x800')
  const [error, setError] = useState<string | null>(null)
  // Mute (M4 D2): AudioContext singleton suspend/resume mutes the global audio stream
  const [muted, setMuted] = useState(false)
  const containerRef = useRef<HTMLDivElement>(null)
  const displayRef = useRef<HTMLDivElement>(null)
  const clientRef = useRef<InstanceType<typeof Guacamole.Client> | null>(null)
  // Connection generation: close / unmount / timeout / a second connect all invalidate the old generation,
  // and after connect's await returns the stale connection is abandoned on that basis (prevents orphan tunnels and state writes after close)
  const connectGenRef = useRef(0)
  const [form] = Form.useForm()

  const cleanup = useCallback(() => {
    if (clientRef.current) {
      clientRef.current.disconnect()
      clientRef.current = null
    }
    // common-js's Display attaches canvas elements; safely empty the container
    if (displayRef.current) {
      while (displayRef.current.firstChild) {
        displayRef.current.removeChild(displayRef.current.firstChild)
      }
    }
  }, [])

  // Note: the destructured clear must not be named clearTimeout — that would shadow the global clearTimeout,
  // which this component still needs later for a real timer (the SSH size-sync debounce)
  const { start: startTimeout, clear: clearConnTimeout } = useConnectionTimeout({
    timeout: CONNECTION_TIMEOUT,
    onTimeout: () => {
      connectGenRef.current++
      cleanup()
      setState('disconnected')
      setShowCredentials(true)
      message.error('连接超时，请检查网络或重试')
    },
    enabled: state === 'connecting',
  })

  // On open, auto-fill the last used credentials (excluding the password) and probe
  // the vault for a saved credential of this target (found → default to one-click connect mode)
  useEffect(() => {
    if (visible) {
      const saved = getRecentDesktopConfig(agentId, host, port)
      if (saved) {
        form.setFieldsValue({
          username: saved.username,
          domain: saved.domain,
        })
      }
      setSavedCred(null)
      setCredMode('manual')
      listVaultCredentials()
        .then((list) => {
          const hit = list.find(
            (c) => c.agentId === agentId && c.host === host && c.port === port && c.protocol === protocol,
          )
          if (hit) {
            setSavedCred(hit)
            setCredMode('saved')
          }
        })
        .catch(() => {/* vault being unavailable does not affect manual-entry connect */})
    }
  }, [visible, agentId, host, port, protocol, form])

  const connect = useCallback(
    async (
      values: {
        username?: string
        password?: string
        domain?: string
        privateKey?: string
        useSaved?: boolean
      },
      opts?: { saveToVault?: boolean },
    ) => {
      setError(null)
      setState('connecting')
      setShowCredentials(false)
      startTimeout()
      const gen = ++connectGenRef.current
      try {
        // Credentials only go into the ticket (the server later puts them into guacd's connect instruction), not into the URL;
        // with useSaved the browser holds zero credentials — the server injects them from the vault
        const { ticket } = await createRemoteTicket({
          agentId,
          host,
          port,
          protocol: protocol as RemoteProtocol,
          username: values.username,
          password: values.password,
          domain: values.domain,
          privateKey: values.privateKey,
          width: Number(resolution.split('x')[0]) || 1280,
          height: Number(resolution.split('x')[1]) || 800,
          useSaved: values.useSaved,
        })
        if (gen !== connectGenRef.current) {
          clearConnTimeout()
          return
        }
        // After the connection is initiated, save to the vault on demand (a save failure does not block the connection, only notifies)
        if (opts?.saveToVault) {
          try {
            await saveVaultCredential({
              agentId,
              host,
              port,
              protocol: protocol as RemoteProtocol,
              username: values.username,
              password: values.password,
              privateKey: values.privateKey,
              domain: values.domain,
            })
            const list = await listVaultCredentials()
            const hit = list.find(
              (c) => c.agentId === agentId && c.host === host && c.port === port && c.protocol === protocol,
            )
            setSavedCred(hit ?? null)
            setCredMode(hit ? 'saved' : 'manual')
          } catch {
            message.warning('连接已发起，但凭据保存到保险箱失败')
          }
        }
        saveDesktopConfig({
          name: `${host}:${port}`,
          agentId,
          host,
          port,
          username: values.username || '',
          domain: values.domain || '',
          width: Number(resolution.split('x')[0]) || 1280,
          height: Number(resolution.split('x')[1]) || 800,
        })
        if (gen !== connectGenRef.current) {
          clearConnTimeout()
          return
        }

        const wsProtocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
        // The ticket goes in the URL query: common-js's WebSocketTunnel hardcodes the subprotocol
        // "guacamole" and connect(data) appends to the query (see D3 "dual-channel ticket")
        const tunnel = new Guacamole.WebSocketTunnel(
          `${wsProtocol}//${window.location.host}/api/remote/guacamole`,
        )
        const client = new Guacamole.Client(tunnel)
        clientRef.current = client

        client.onerror = (status) => {
          clearConnTimeout()
          setState('disconnected')
          setShowCredentials(true)
          setError(status?.message || '远程桌面连接失败')
          message.error(status?.message || '远程桌面连接失败')
        }
        client.onclipboard = (streams, mimetype) => {
          if (mimetype !== 'text/plain') return
          const reader = new Guacamole.StringReader(streams[0])
          let text = ''
          reader.ondata = (chunk) => {
            text += chunk
          }
          reader.onend = () => {
            navigator.clipboard.writeText(text).catch(() => {})
          }
        }

        const display = client.getDisplay()
        displayRef.current?.appendChild(display.getElement())

        // Touch → mouse: Guacamole.Mouse already handles touch events (iPad Safari acceptance item)
        const mouse = new Guacamole.Mouse(display.getElement())
        mouse.onmousedown = mouse.onmouseup = mouse.onmousemove = (s) => {
          client.sendMouseState(s)
        }
        const keyboard = new Guacamole.Keyboard(document)
        keyboard.onkeydown = (keysym) => client.sendKeyEvent(1, keysym)
        keyboard.onkeyup = (keysym) => client.sendKeyEvent(0, keysym)

        // connect(data)'s data lands in the WS URL query; the gateway exchanges the ticket for real credentials
        client.connect(`ticket=${encodeURIComponent(ticket)}`)
        clearConnTimeout()
        setState('connected')
      } catch (err) {
        clearConnTimeout()
        if (gen !== connectGenRef.current) return
        setState('disconnected')
        setShowCredentials(true)
        const msg = err instanceof Error ? err.message : '连接失败'
        setError(msg)
        message.error(msg)
      }
    },
    [agentId, host, port, protocol, resolution, startTimeout, clearConnTimeout],
  )

  const handleDisconnect = useCallback(() => {
    connectGenRef.current++
    cleanup()
    setState('disconnected')
    setShowCredentials(true)
    if (isFullscreen) {
      document.exitFullscreen?.()
      setIsFullscreen(false)
    }
  }, [cleanup, isFullscreen])

  const handleClose = useCallback(() => {
    connectGenRef.current++
    cleanup()
    setState('disconnected')
    setShowCredentials(true)
    setIsFullscreen(false)
    onClose()
  }, [cleanup, onClose])

  // ==== Vault actions ====

  // One-click connect: use_saved, zero credentials in the browser
  const connectWithSaved = useCallback(() => {
    void connect({ useSaved: true })
  }, [connect])

  const doDeleteSaved = useCallback(async () => {
    if (!savedCred) return
    try {
      await deleteVaultCredential(savedCred.id)
      message.success('已删除保存的凭据')
      setSavedCred(null)
      setCredMode('manual')
    } catch {
      message.error('删除失败，请重试')
    }
  }, [savedCred])

  // Form submit: "save" checked but second-factor verification not yet passed → pop verification first, stash the follow-up action
  const handleFormFinish = useCallback(
    (values: {
      saveCred?: boolean
      username?: string
      password?: string
      domain?: string
      privateKey?: string
    }) => {
      const run = (saveCred: boolean) => {
        const { saveCred: _omit, ...credValues } = values
        void connect(credValues, { saveToVault: saveCred })
      }
      if (values.saveCred && !hasVaultToken()) {
        pendingVaultAction.current = 'save-connect'
        pendingFormValues.current = values as unknown as Record<string, string>
        setVaultVerifyVisible(true)
        return
      }
      run(!!values.saveCred)
    },
    [connect],
  )

  // After second-factor verification passes, resume the stashed action
  const handleVaultVerified = useCallback(() => {
    setVaultVerifyVisible(false)
    const action = pendingVaultAction.current
    const values = pendingFormValues.current
    pendingVaultAction.current = null
    pendingFormValues.current = null
    if (action === 'save-connect' && values) {
      const { saveCred, ...credValues } = values as unknown as {
        saveCred?: boolean
        username?: string
        password?: string
        domain?: string
        privateKey?: string
      }
      void connect(credValues, { saveToVault: saveCred === true })
    } else if (action === 'delete') {
      void doDeleteSaved()
    }
  }, [connect, doDeleteSaved])

  const handleDeleteSavedClick = useCallback(() => {
    if (!hasVaultToken()) {
      pendingVaultAction.current = 'delete'
      setVaultVerifyVisible(true)
      return
    }
    void doDeleteSaved()
  }, [doDeleteSaved])

  const handleToggleFullscreen = useCallback(() => {
    if (isFullscreen) {
      document.exitFullscreen?.()
      setIsFullscreen(false)
    } else {
      containerRef.current?.requestFullscreen?.()
      setIsFullscreen(true)
    }
  }, [isFullscreen])

  const handleResolutionChange = useCallback((width: number, height: number) => {
    clientRef.current?.sendSize(width, height)
    setResolution(`${width}x${height}`)
  }, [])

  // Reverse clipboard (browser → remote): guacd's ssh plugin receives the clipboard stream instruction,
  // matched on the browser side by common-js's createClipboardStream + StringWriter (the official pattern;
  // the Go gateway is a byte pipe and passes it through verbatim). SSH session clipboard is now bidirectional:
  //   - forward: client.onclipboard (remote → navigator.clipboard), shared by all three protocols
  //   - reverse: this function (browser → remote), wired only for SSH (see the effect below)
  // Plain text, single layer (a design "won't do": rich clipboard formats RTF/HTML)
  const sendClipboardToRemote = useCallback((text: string) => {
    const client = clientRef.current
    if (!client) return
    if (!text) return
    const writer = new Guacamole.StringWriter(client.createClipboardStream('text/plain'))
    // API names verified against the library source (dist/esm lines 14188/14197): sendText + sendEnd,
    // there is no send — sendEnd closes the stream, otherwise the remote-side stream stays open forever
    writer.sendText(text)
    writer.sendEnd()
  }, [])

  // Toolbar "paste to remote" button (rendered for SSH only): reads the browser clipboard and pushes it to the remote.
  // The Clipboard API's readText needs a user gesture + permission; on failure the fallback hint is to use
  // Ctrl+V inside the terminal (not silently swallowed)
  const handlePasteToRemote = useCallback(() => {
    navigator.clipboard
      .readText()
      .then((text) => sendClipboardToRemote(text))
      .catch(() => message.warning('读取浏览器剪贴板失败，可在终端内按 Ctrl+V 粘贴'))
  }, [sendClipboardToRemote])

  // Mute: AudioContext singleton suspend/resume (RawAudioPlayer connects directly to
  // context.destination internally; plugging a GainNode in from outside must replicate its playback logic, which is
  // off-limits for "free improvisation" — see todo.md M4 D2)
  const toggleMute = useCallback(() => {
    const ctx = Guacamole.AudioContextFactory?.getAudioContext()
    if (!ctx) return
    if (muted) {
      void ctx.resume()
      setMuted(false)
    } else {
      void ctx.suspend()
      setMuted(true)
    }
  }, [muted])

  useEffect(() => {
    const handler = () => setIsFullscreen(!!document.fullscreenElement)
    document.addEventListener('fullscreenchange', handler)
    return () => document.removeEventListener('fullscreenchange', handler)
  }, [])

  // Two SSH-only channels (docs/remote-access-integration-design.md on-real-machine acceptance items
  // "terminal renders correctly (vim/top fullscreen programs), and columns/rows change when the window size changes"
  // and "bidirectional clipboard"). RDP/VNC never take this path: there the size semantics are "switch remote resolution"
  // (driven by the toolbar dropdown; following the window would become "the desktop is as big as the window"), and the clipboard keeps
  // the existing forward-only direction (client.onclipboard) — zero behavior change for the desktop path.
  useEffect(() => {
    if (protocol !== 'ssh' || state !== 'connected') return
    const el = displayRef.current
    if (!el) return

    // Size sync: guacd's ssh plugin converts terminal columns/rows from the pixel size given by the `size` instruction
    // plus default font metrics; without sync, once the window resizes after connect, vim/top keeps the old column/row count
    // and a black band is left on the right. Dragging the window/toggling fullscreen fires a burst of resize events; debounce and send only the last one.
    let timer: ReturnType<typeof setTimeout> | null = null
    const pushSize = (width: number, height: number) => {
      // When the container is not laid out (display:none, jsdom without layout) the size is 0; sending it would compute
      // columns/rows as 0/1 and actually break the terminal — just skip
      if (width <= 0 || height <= 0) return
      if (timer) clearTimeout(timer)
      timer = setTimeout(() => {
        clientRef.current?.sendSize(Math.round(width), Math.round(height))
      }, RESIZE_DEBOUNCE_MS)
    }
    // After connect, push once for the current window (ResizeObserver's first callback carries the same value; debounce merges them into one)
    pushSize(el.clientWidth, el.clientHeight)
    const ro = new ResizeObserver((entries) => {
      const box = entries[0].contentRect
      pushSize(box.width, box.height)
    })
    ro.observe(el)

    // Reverse clipboard: terminal Ctrl+V (the paste event carries its own data, not subject to Clipboard API
    // permission restrictions). Must be bound on document — paste bubbles up from "the currently focused element",
    // and the desktop branch has no focusable element (canvas has no tabindex), so focus actually rests on
    // the body/Modal container; binding the display container would never receive it. This effect only mounts
    // when state === 'connected'; the credentials form (username/private key TextArea) is not in the DOM
    // at that moment, so nothing gets pasted by mistake; the input guard defends against future UI adding inputs in the connected state.
    const onPaste = (ev: ClipboardEvent) => {
      const target = ev.target
      if (
        target instanceof HTMLElement &&
        target.closest('input, textarea, [contenteditable="true"]')
      ) {
        return
      }
      const text = ev.clipboardData?.getData('text/plain')
      if (text) sendClipboardToRemote(text)
    }
    document.addEventListener('paste', onPaste)

    return () => {
      if (timer) clearTimeout(timer)
      ro.disconnect()
      document.removeEventListener('paste', onPaste)
    }
  }, [protocol, state, sendClipboardToRemote])

  useEffect(
    () => () => {
      connectGenRef.current++
      cleanup()
    },
    [cleanup],
  )

  // visible flipping to false also invalidates in-flight connections (the parent may set visible=false without going through handleClose)
  useEffect(() => {
    if (!visible) connectGenRef.current++
  }, [visible])

  if (showCredentials && state === 'disconnected') {
    return (
      <Modal
        title={
          title ||
          `${protocol.toUpperCase()} ${protocol === 'ssh' ? '终端' : '远程桌面'} - ${host}:${port}`
        }
        open={visible}
        onCancel={handleClose}
        width={420}
        footer={null}
      >
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 16 }}
          message="经 Guacamole 网关连接"
          description="口令仅经加密通道转发到 guacd 的 connect 指令，不落盘、不进日志；勾选保存后以 AES-GCM 加密存于服务端保险箱。"
        />
        {savedCred && credMode === 'saved' && (
          <div style={{ marginBottom: 16 }}>
            <Alert
              type="success"
              showIcon
              style={{ marginBottom: 12 }}
              message={`已保存凭据：${savedCred.username}`}
              description="连接时由服务端自动注入，浏览器不经手明文。"
            />
            <Space style={{ display: 'flex', justifyContent: 'flex-end' }}>
              <Button danger onClick={handleDeleteSavedClick}>
                删除已存
              </Button>
              <Button onClick={() => setCredMode('manual')}>使用新凭据</Button>
              <Button type="primary" onClick={connectWithSaved}>
                使用已保存凭据连接（{savedCred.username}）
              </Button>
            </Space>
          </div>
        )}
        {(!savedCred || credMode === 'manual') && (
        <Form
          form={form}
          layout="vertical"
          onFinish={handleFormFinish}
        >
          {protocol === 'rdp' ? (
            <>
              <Form.Item
                label="用户名"
                name="username"
                rules={[{ required: true, message: '请输入用户名' }]}
              >
                <Input placeholder="administrator" autoFocus />
              </Form.Item>
              <Form.Item label="密码" name="password">
                <Input.Password placeholder="password" />
              </Form.Item>
              <Form.Item label="域" name="domain">
                <Input placeholder="(可选)" />
              </Form.Item>
            </>
          ) : protocol === 'ssh' ? (
            <>
              <Form.Item
                label="用户名"
                name="username"
                rules={[{ required: true, message: '请输入用户名' }]}
              >
                <Input placeholder="root" autoFocus />
              </Form.Item>
              <Form.Item label="密码" name="password">
                <Input.Password placeholder="(可选) 口令认证" />
              </Form.Item>
              <Form.Item
                label="私钥"
                name="privateKey"
                extra="PEM 私钥（优先于口令），仅经票据转发到 guacd，不落盘"
              >
                <Input.TextArea
                  rows={4}
                  placeholder="(可选) -----BEGIN OPENSSH PRIVATE KEY-----"
                  style={{ fontFamily: 'monospace' }}
                />
              </Form.Item>
            </>
          ) : (
            <Form.Item label="VNC 密码" name="password">
              <Input.Password placeholder="(可选) VNC 密码" autoFocus />
            </Form.Item>
          )}
          {error && (
            <Alert type="error" showIcon message={error} style={{ marginBottom: 16 }} />
          )}
          <Form.Item name="saveCred" valuePropName="checked" style={{ marginBottom: 12 }}>
            <Checkbox>保存凭据到服务器（下次一键连接；保存前需再次验证身份）</Checkbox>
          </Form.Item>
          <Space style={{ display: 'flex', justifyContent: 'flex-end' }}>
            <Button onClick={handleClose}>取消</Button>
            <Button type="primary" htmlType="submit">
              连接
            </Button>
          </Space>
        </Form>
        )}
        <VaultVerifyModal
          visible={vaultVerifyVisible}
          title={pendingVaultAction.current === 'delete' ? '验证以删除已存凭据' : '验证以保存凭据'}
          onVerified={handleVaultVerified}
          onCancel={() => setVaultVerifyVisible(false)}
        />
      </Modal>
    )
  }

  return (
    <Modal
      title={null}
      open={visible}
      onCancel={handleClose}
      footer={null}
      width={isFullscreen ? '100vw' : 1320}
      style={isFullscreen ? { top: 0, maxWidth: '100vw', paddingBottom: 0 } : undefined}
      styles={{
        body: { padding: 0, background: '#1e1e1e', height: isFullscreen ? '100vh' : 800 },
      }}
      closable={!isFullscreen}
      destroyOnClose
    >
      <div
        ref={containerRef}
        style={{ display: 'flex', flexDirection: 'column', height: '100%', background: '#000' }}
      >
        <RemoteToolbar
          state={state as ConnectionState}
          resolution={resolution}
          isFullscreen={isFullscreen}
          // SSH size follows the window (see the effect above); the fixed-resolution dropdown and the "paste to remote"
          // button only make sense/are usable for desktop protocols
          showResolution={protocol !== 'ssh'}
          onToggleFullscreen={handleToggleFullscreen}
          onDisconnect={handleDisconnect}
          onClipboardPaste={protocol === 'ssh' ? handlePasteToRemote : undefined}
          onResolutionChange={handleResolutionChange}
          extraActions={[
            {
              key: 'mute',
              label: muted ? '取消静音' : '静音',
              icon: muted ? <AudioMutedOutlined /> : <SoundOutlined />,
              onClick: toggleMute,
            },
          ]}
        >
          {error && <span style={{ color: '#ff4d4f' }}>{error}</span>}
        </RemoteToolbar>
        <div
          style={{
            flex: 1,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
            overflow: 'hidden',
          }}
        >
          {state === 'connecting' && (
            <div style={{ color: '#888', fontSize: 16 }}>
              正在连接到 {host}:{port}...
            </div>
          )}
          <div
            ref={displayRef}
            style={{
              width: '100%',
              height: '100%',
              display: state === 'connected' ? 'block' : 'none',
            }}
          />
          {state === 'disconnected' && !showCredentials && (
            <div style={{ color: '#888', fontSize: 16 }}>连接已断开</div>
          )}
        </div>
      </div>
    </Modal>
  )
}

export default GuacamoleModal
