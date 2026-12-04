declare module '*.svg' {
  const content: string
  export default content
}

declare module '*.css' {
  const content: { [className: string]: string }
  export default content
}

declare module '*.less' {
  const content: { [className: string]: string }
  export default content
}

declare module '@novnc/novnc' {
  interface RFBOptions {
    credentials?: { password?: string }
    wsProtocols?: string[]
  }

  export default class RFB {
    constructor(target: HTMLElement, url: string, options?: RFBOptions)
    disconnect(): void
    sendCredentials(creds: { password: string }): void
    sendKey(keysym: number, code: string, down?: boolean): void
    sendCtrlAltDel(): void
    focus(): void
    blur(): void
    scaleViewport: boolean
    resizeSession: boolean
    viewOnly: boolean
    addEventListener(event: string, handler: (e: Event) => void): void
    removeEventListener(event: string, handler: (e: Event) => void): void
  }
}

declare module 'guacamole-common-js' {
  // guacamole-common-js 1.5.0 ships no type declarations (UMD/ESM bundle, only export default).
  // Same approach as @novnc/novnc: declare only the APIs this project uses, no invented protocol details.
  // Design: docs/remote-desktop-guacamole-design.md (D1/D2/D3).

  export interface Tunnel {
    connect(data?: string): void
    disconnect(): void
    sendMessage(...elements: unknown[]): void
    oninstruction?: (opcode: string, parameters: string[]) => void
    onerror?: (status: { code: number; message: string }) => void
    onstatechange?: (state: number) => void
  }

  /** Tunnel base instance: receiveInstruction/setState drive the duck tunnel
   *  for SessionRecording's tunnel branch (see GuacPlayer makeBlobTunnel) */
  export interface TunnelBase extends Tunnel {
    /** Inject one parsed instruction (dispatches oninstruction internally) */
    receiveInstruction(opcode: string, parameters: string[]): void
    /** Advance tunnel state (dispatches onstatechange internally; CLOSED triggers recording finalization) */
    setState(state: number): void
  }

  export interface DisplayElement {
    getElement(): HTMLElement
  }

  export interface MouseState {
    x: number
    y: number
    button: number
    buttons: number
  }

  const Guacamole: {
    /** WS tunnel: connect(data) lands in the URL query as `?`+data, subprotocol hardcoded as "guacamole" */
    WebSocketTunnel: new (tunnelURL: string) => Tunnel
    /** Tunnel base: new it and override connect to make a duck tunnel (State is a static enum) */
    Tunnel: {
      new (): TunnelBase
      State: { OPEN: number; CLOSED: number }
    }
    Client: new (tunnel: Tunnel) => {
      connect(data?: string): void
      disconnect(): void
      getDisplay(): DisplayElement
      sendMouseState(state: MouseState): void
      sendKeyEvent(pressed: 0 | 1, keysym: number): void
      sendSize(width: number, height: number): void
      /**
       * Create a remote clipboard write stream (sends the `clipboard` instruction internally); used
       * for the reverse direction (browser -> remote); pair the returned stream with StringWriter to write text
       */
      createClipboardStream(mimetype: string): unknown
      onclipboard?: (
        streams: Record<string, unknown>,
        mimetype: string,
      ) => void
      onstatechange?: (state: number) => void
      onerror?: (status: { code: number; message: string }) => void
    }
    Mouse: new (element: HTMLElement) => {
      onmousedown?: (state: MouseState) => void
      onmouseup?: (state: MouseState) => void
      onmousemove?: (state: MouseState) => void
    }
    Keyboard: new (element: HTMLElement | Document) => {
      onkeydown?: (keysym: number) => void
      onkeyup?: (keysym: number) => void
    }
    StringReader: new (stream: unknown) => {
      ondata?: (chunk: string) => void
      onend?: () => void
    }
    /** Write text to an output stream (pairs with the return value of Client.createClipboardStream).
     *  API names verified against library source (dist/esm lines 14188/14197): sendText/sendEnd;
     *  the official clipboard pattern is sendText then sendEnd to close the stream */
    StringWriter: new (stream: unknown) => {
      sendText(text: string): void
      sendEnd(): void
      onack?: (status: { code: number; message: string }) => void
    }
    /** Web Audio API AudioContext singleton factory (used internally by RawAudioPlayer for playback) */
    AudioContextFactory: {
      getAudioContext(): {
        suspend(): Promise<void>
        resume(): Promise<void>
        state: string
      } | null
    }
    /** .guac session recording playback: builds a PlaybackTunnel + Client internally with an automatic keyframe index.
     *  The official 1.5.0 dist Blob-parameter branch lacks the recordingBlob=source assignment (always 0 frames);
     *  pass a tunnel to take the tunnel branch (GuacPlayer makeBlobTunnel) -- see component comments */
    SessionRecording: new (source: Blob | Tunnel) => {
      /** Start the data flow when source is a tunnel (duck tunnel injects instructions here) */
      connect(): void
      disconnect(): void
      play(): void
      pause(): void
      seek(position: number, callback?: () => void): void
      getDisplay(): DisplayElement
      getDuration(): number
      getPosition(): number
      isPlaying(): boolean
      onplay?: () => void
      onpause?: () => void
      onseek?: (position: number) => void
      onerror?: (status: { code: number; message: string }) => void
    }
  }

  export default Guacamole
}

