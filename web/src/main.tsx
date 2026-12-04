import React from 'react'
import ReactDOM from 'react-dom/client'
// Under React 19, antd v5 static methods (message/Modal.confirm etc.) rely on this patch to switch to createRoot
import '@ant-design/v5-patch-for-react-19'
import { ConfigProvider } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import App from './App'
import './index.css'

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <ConfigProvider locale={zhCN}>
      <App />
    </ConfigProvider>
  </React.StrictMode>,
)
