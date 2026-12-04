import { useEffect, useState } from 'react'
import { message } from 'antd'
import { api } from '@/services/api'
import type { UserInfo } from '@/types'
import { logger } from '@/utils/logger'
import { getApiErrorMessage } from '@/utils/apiError'
import { useSettingsContext } from '@/contexts/useSettingsContext'
import type { GeneralSettingsValues } from './GeneralSettings'

// Unified management of the settings page: user info, saving settings, TOTP disable flow
export const useSettings = () => {
  const { settings, updateSettings } = useSettingsContext()
  const [loading, setLoading] = useState(false)
  const [userInfo, setUserInfo] = useState<UserInfo | null>(null)
  const [totpVerifyCode, setTotpVerifyCode] = useState('')
  const [disablingTOTP, setDisablingTOTP] = useState(false)
  const [showDisableModal, setShowDisableModal] = useState(false)

  // Fetch the current user info (including TOTP status); fall back to localStorage on failure
  useEffect(() => {
    const fetchUserInfo = async () => {
      try {
        const info = await api.getCurrentUser()
        setUserInfo(info)
      } catch (err) {
        logger.error('Failed to fetch user info:', err)
        const username = localStorage.getItem('username')
        if (username) {
          setUserInfo({
            id: localStorage.getItem('userId') || '',
            username,
            role: localStorage.getItem('role') || 'user',
            permissions: [],
            totp_enabled: false,
          })
        }
      }
    }
    void fetchUserInfo()
  }, [])

  const saveSettings = async (values: GeneralSettingsValues) => {
    setLoading(true)
    try {
      // Clearing a form InputNumber yields null, which the API layer does not accept -> strip it
      await api.saveSettings({ ...values, refreshInterval: values.refreshInterval ?? undefined })
      updateSettings({
        siteName: values.siteName ?? settings.siteName,
        refreshInterval: values.refreshInterval ?? settings.refreshInterval,
        enableNotifications: values.enableNotifications ?? settings.enableNotifications,
        theme: values.theme ?? settings.theme,
        themeColor: values.themeColor ?? settings.themeColor,
        // A skin card takes effect on click (not via the form); on save keep the current value instead of falling back
        themeSkin: values.themeSkin ?? settings.themeSkin,
        compactMode: values.compactMode ?? settings.compactMode,
        showResourceCount: values.showResourceCount ?? settings.showResourceCount,
      })
      message.success('设置已保存')
    } catch (err) {
      const errorMsg = getApiErrorMessage(err, '保存设置失败')
      message.error(errorMsg)
    } finally {
      setLoading(false)
    }
  }

  // Submit disabling TOTP: requires a 6-digit verification code
  const disableTOTP = async () => {
    if (!totpVerifyCode || totpVerifyCode.length !== 6) {
      message.warning('请输入 6 位验证码')
      return
    }

    setDisablingTOTP(true)
    try {
      await api.disableTOTP(totpVerifyCode)
      message.success('TOTP 已禁用')
      setShowDisableModal(false)
      setTotpVerifyCode('')
      if (userInfo) {
        setUserInfo({ ...userInfo, totp_enabled: false, totp_setup_at: undefined })
      }
    } catch (err) {
      const errorMsg = getApiErrorMessage(err, '操作失败')
      message.error(errorMsg)
    } finally {
      setDisablingTOTP(false)
    }
  }

  return {
    loading,
    settings,
    userInfo,
    totpVerifyCode,
    disablingTOTP,
    showDisableModal,
    setTotpVerifyCode,
    setShowDisableModal,
    saveSettings,
    disableTOTP,
  }
}
