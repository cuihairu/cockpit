import { useState } from 'react'
import { Form, Input, Button, App, Checkbox } from 'antd'
import { UserOutlined, LockOutlined } from '@ant-design/icons'
import { useNavigate, Link } from 'react-router-dom'
import { useUser } from '@/contexts/useUser'
import { TOTPRequiredError } from '@/contexts/userTypes'
import logo from '@/assets/logo.svg'
import './index.less'

const LoginContent = () => {
  const [loading, setLoading] = useState(false)
  const navigate = useNavigate()
  const { login } = useUser()
  const { message } = App.useApp()
  const [form] = Form.useForm()

  const onFinish = async (values: { username: string; password: string; remember?: boolean }) => {
    setLoading(true)
    try {
      await login(values.username, values.password)
      message.success('登录成功')
      navigate('/')
    } catch (error) {
      if (error instanceof TOTPRequiredError) {
        // Secondary verification is required, redirect to the TOTP verification page
        const { tmp_token, username } = error.response
        navigate(`/totp-verify?tmp_token=${tmp_token}&username=${username}`)
      } else {
        message.error('用户名或密码错误')
      }
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="login-container">
      <div className="login-background">
        <div className="login-bg-circle circle-1"></div>
        <div className="login-bg-circle circle-2"></div>
        <div className="login-bg-circle circle-3"></div>
      </div>
      <div className="login-box">
        <div className="login-logo-section">
          <img src={logo} alt="Cockpit" className="login-logo" />
          <h1 className="login-title">Cockpit</h1>
          <p className="login-subtitle">个人混合基础设施控制台</p>
        </div>
        <Form
          form={form}
          name="login"
          onFinish={onFinish}
          autoComplete="off"
          size="large"
          initialValues={{
            remember: true
          }}
          className="login-form"
        >
          <Form.Item
            name="username"
            rules={[{ required: true, message: '请输入用户名' }]}
          >
            <Input
              prefix={<UserOutlined />}
              placeholder="用户名"
              variant="borderless"
            />
          </Form.Item>
          <Form.Item
            name="password"
            rules={[{ required: true, message: '请输入密码' }]}
          >
            <Input.Password
              prefix={<LockOutlined />}
              placeholder="密码"
              variant="borderless"
            />
          </Form.Item>
          <Form.Item>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <Form.Item name="remember" valuePropName="checked" noStyle>
                <Checkbox>记住账号</Checkbox>
              </Form.Item>
              <Link to="/forgot-password" style={{ fontSize: 14 }}>
                忘记密码？
              </Link>
            </div>
          </Form.Item>
          <Form.Item>
            <Button type="primary" htmlType="submit" block loading={loading} className="login-button">
              登 录
            </Button>
          </Form.Item>
        </Form>
        <div className="login-footer">
          <p>管理员账号由 ADMIN_USERNAME / ADMIN_PASSWORD 初始化</p>
        </div>
      </div>
    </div>
  )
}

// Wrapped in the App component to support the message context
const Login = () => {
  return (
    <App>
      <LoginContent />
    </App>
  )
}

export default Login
