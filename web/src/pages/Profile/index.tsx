import { useEffect, useEffectEvent, useState } from 'react'
import { Card, Form, Input, Button, message, Descriptions, Avatar, Space, Divider } from 'antd'
import { UserOutlined, MailOutlined, LockOutlined, SaveOutlined } from '@ant-design/icons'
import { useUser } from '@/contexts/useUser'
import { api } from '@/services/api'
import { getApiErrorMessage } from '@/utils/apiError'
import type { UserInfo } from '@/types'

interface ProfileFormValues {
  email?: string
  phone?: string
  department?: string
}

interface PasswordFormValues {
  currentPassword: string
  newPassword: string
  confirmPassword: string
}

const Profile = () => {
  const { user, updateUser } = useUser()
  const [loading, setLoading] = useState(false)
  const [profileForm] = Form.useForm<ProfileFormValues>()
  const [passwordForm] = Form.useForm()

  const applyProfile = (currentUser: Pick<UserInfo, 'id' | 'username' | 'email' | 'phone' | 'department' | 'role'>) => {
    profileForm.setFieldsValue({
      email: currentUser.email || '',
      phone: currentUser.phone || '',
      department: currentUser.department || '',
    })

    updateUser({
      id: currentUser.id,
      username: currentUser.username,
      email: currentUser.email,
      phone: currentUser.phone,
      department: currentUser.department,
      role: currentUser.role,
    })
  }

  const applyCurrentProfile = useEffectEvent(applyProfile)

  useEffect(() => {
    let ignore = false

    const syncProfile = async () => {
      if (!user) return

      try {
        const currentUser = await api.getCurrentUser()
        if (!ignore) {
          applyCurrentProfile(currentUser)
        }
      } catch (err) {
        if (!ignore) {
          message.error(getApiErrorMessage(err, '加载个人信息失败'))
          applyCurrentProfile({
            id: user.id,
            username: user.username,
            email: user.email,
            phone: user.phone,
            department: user.department,
            role: user.role,
          })
        }
      }
    }

    void syncProfile()

    return () => {
      ignore = true
    }
    // Depend on the user identity rather than the object reference: applyProfile → updateUser calls setUser and
    // produces a new object, so using user as a dependency would make profile sync trigger another fetch (an infinite /api/me loop).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [user?.id])

  const handleProfileSave = async (values: ProfileFormValues) => {
    setLoading(true)
    try {
      const result = await api.updateProfile({
        email: values.email,
        phone: values.phone,
        department: values.department,
      })
      applyProfile({
        id: result.id || user?.id || '',
        username: result.username || user?.username || '',
        email: result.email,
        phone: result.phone,
        department: result.department,
        role: user?.role || 'user',
      })
      message.success('个人信息已更新')
    } catch (err) {
      const errorMsg = getApiErrorMessage(err, '更新个人信息失败')
      message.error(errorMsg)
    } finally {
      setLoading(false)
    }
  }

  const handlePasswordChange = async (values: PasswordFormValues) => {
    setLoading(true)
    try {
      await api.changePassword(values.currentPassword, values.newPassword)
      message.success('密码已修改')
      passwordForm.resetFields()
    } catch (err) {
      const errorMsg = getApiErrorMessage(err, '修改密码失败')
      message.error(errorMsg)
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="page-container">
      <Space direction="vertical" style={{ width: '100%' }} size="large">
        {/* Profile card */}
        <Card title="个人信息">
          <Space direction="vertical" style={{ width: '100%' }} size="large">
            <Space size="large">
              <Avatar size={80} icon={<UserOutlined />} />
              <Descriptions column={1}>
                <Descriptions.Item label="用户名">{user?.username || 'Admin'}</Descriptions.Item>
                <Descriptions.Item label="角色">{user?.role === 'admin' ? '管理员' : '用户'}</Descriptions.Item>
                <Descriptions.Item label="状态">在线</Descriptions.Item>
              </Descriptions>
            </Space>

            <Divider />

            <Form
              form={profileForm}
              layout="vertical"
              onFinish={handleProfileSave}
            >
              <Form.Item
                label="邮箱"
                name="email"
                rules={[{ type: 'email', message: '请输入有效的邮箱地址' }]}
              >
                <Input prefix={<MailOutlined />} placeholder="请输入邮箱" />
              </Form.Item>

              <Form.Item label="手机号" name="phone">
                <Input placeholder="请输入手机号" />
              </Form.Item>

              <Form.Item label="部门" name="department">
                <Input placeholder="请输入部门" />
              </Form.Item>

              <Form.Item>
                <Button type="primary" htmlType="submit" icon={<SaveOutlined />} loading={loading}>
                  保存信息
                </Button>
              </Form.Item>
            </Form>
          </Space>
        </Card>

        {/* Change password card */}
        <Card title="修改密码">
          <Form
            form={passwordForm}
            layout="vertical"
            onFinish={handlePasswordChange}
          >
            <Form.Item
              label="当前密码"
              name="currentPassword"
              rules={[{ required: true, message: '请输入当前密码' }]}
            >
              <Input.Password prefix={<LockOutlined />} placeholder="请输入当前密码" />
            </Form.Item>

            <Form.Item
              label="新密码"
              name="newPassword"
              rules={[
                { required: true, message: '请输入新密码' },
                { min: 6, message: '密码长度至少 6 位' },
              ]}
            >
              <Input.Password prefix={<LockOutlined />} placeholder="请输入新密码（至少 6 位）" />
            </Form.Item>

            <Form.Item
              label="确认密码"
              name="confirmPassword"
              dependencies={['newPassword']}
              rules={[
                { required: true, message: '请确认新密码' },
                ({ getFieldValue }) => ({
                  validator(_, value) {
                    if (!value || getFieldValue('newPassword') === value) {
                      return Promise.resolve()
                    }
                    return Promise.reject(new Error('两次输入的密码不一致'))
                  },
                }),
              ]}
            >
              <Input.Password prefix={<LockOutlined />} placeholder="请再次输入新密码" />
            </Form.Item>

            <Form.Item>
              <Button type="primary" htmlType="submit" icon={<SaveOutlined />} loading={loading}>
                修改密码
              </Button>
            </Form.Item>
          </Form>
        </Card>
      </Space>
    </div>
  )
}

export default Profile
