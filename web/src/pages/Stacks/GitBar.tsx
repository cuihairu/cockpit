import { useState } from 'react'
import axios from 'axios'
import { useMutation, useQueries, useQueryClient } from '@tanstack/react-query'
import { Alert, Button, Form, Input, Modal, Space, Typography, message } from 'antd'
import { BranchesOutlined } from '@ant-design/icons'
import { api } from '@/services/api'
import type { StackGitStatus } from '@/types'
import { PermGuard } from '@/components/PermGuard'
import { extractApiError } from './shared'

// GitBar (P2 ① Git-to-deploy): shows per agent the stacks repo attach status and drift,
// with "attach repo / pull updates" entries. Design intent:
//  - Not attached (not-a-repo) is the normal state: show only one low-key attach entry, no alert;
//  - Agent without git (git-unavailable): warning notice, no actions offered;
//  - Drift (local changes vs repo): warning lists the changed files — UI edits from
//    stack.file.save are drift by nature, notify rather than block;
//  - behind>0 (remote had new commits at last fetch): info + pull button;
//  - pull 409 (dirty tree conflict): guide the user to resolve drift first;
//  - Old agent does not know git.status (502): skip silently, no noise.

interface GitAgent {
  id: string
  hostname: string
}

// Max entries shown in the drift list (beyond that collapses into "and N more changes")
const DRIFT_PREVIEW_LIMIT = 5

const GitBar = ({ agents }: { agents: GitAgent[] }) => {
  const queryClient = useQueryClient()
  // Attach modal: null = closed; otherwise records the agent pending attach
  const [attachAgent, setAttachAgent] = useState<GitAgent | null>(null)
  const [form] = Form.useForm<{ remote: string; branch: string }>()

  const statuses = useQueries({
    queries: agents.map((a) => ({
      queryKey: ['stack-git', a.id],
      queryFn: () => api.getStackGit(a.id),
      retry: false,
    })),
  })

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ['stack-git'] })
    void queryClient.invalidateQueries({ queryKey: ['stacks'] })
  }

  // pull / attach share one mutation: empty payload = pull of an already attached repo
  const pullMutation = useMutation({
    mutationFn: (vars: { agentId: string; payload?: { remote: string; branch: string } }) =>
      api.pullStackGit(vars.agentId, vars.payload),
    onSuccess: (res, vars) => {
      message.success(
        `「${vars.agentId}」已同步到 ${res.branch ?? '-'}@${res.head ?? '-'}（远端 ${res.remote ?? '-'}）`,
      )
      setAttachAgent(null)
      refresh()
    },
    onError: (err, vars) => {
      if (axios.isAxiosError(err) && err.response?.status === 409) {
        message.warning(`「${vars.agentId}」存在本地改动，与远端冲突：请先处理 drift（保留或还原后再拉取）`)
        return
      }
      message.error(`Git 拉取失败: ${extractApiError(err)}`)
    },
  })

  const openAttach = (agent: GitAgent) => {
    form.setFieldsValue({ remote: '', branch: 'main' })
    setAttachAgent(agent)
  }

  const submitAttach = () => {
    form
      .validateFields()
      .then((values) => {
        if (attachAgent) {
          pullMutation.mutate({ agentId: attachAgent.id, payload: values })
        }
      })
      .catch(() => {
        // Form validation errors are already shown inline
      })
  }

  // Assemble each row's alert content; skip queries still loading / erroring on old agents
  const rows: { agent: GitAgent; status: StackGitStatus }[] = []
  agents.forEach((agent, i) => {
    const st = statuses[i]?.data
    if (st) {
      rows.push({ agent, status: st })
    }
  })
  if (rows.length === 0 && !statuses.some((q) => q.isLoading)) {
    return null
  }

  return (
    <div style={{ marginBottom: 16 }}>
      {rows.map(({ agent, status }) => {
        if (!status.enabled && status.reason === 'git-unavailable') {
          return (
            <Alert
              key={agent.id}
              type="warning"
              showIcon
              style={{ marginBottom: 8 }}
              message={`${agent.hostname}（${agent.id.slice(0, 12)}）：agent 主机未安装 git，无法使用 Git 同步`}
            />
          )
        }
        if (!status.enabled) {
          // not-a-repo: low-key attach entry
          return (
            <Alert
              key={agent.id}
              type="info"
              showIcon
              style={{ marginBottom: 8 }}
              message={
                <Space size={8} wrap>
                  <span>{`${agent.hostname}（${agent.id.slice(0, 12)}）：stacks 目录未接入 Git 仓库`}</span>
                  <PermGuard perm="stack:write">
                    <Button size="small" icon={<BranchesOutlined />} onClick={() => openAttach(agent)}>
                      接入 Git 仓库
                    </Button>
                  </PermGuard>
                </Space>
              }
            />
          )
        }
        const changes = status.changes ?? []
        const behind = status.behind > 0
        if (changes.length === 0 && !behind) {
          return null
        }
        return (
          <Alert
            key={agent.id}
            type={changes.length > 0 ? 'warning' : 'info'}
            showIcon
            style={{ marginBottom: 8 }}
            message={
              <Space size={8} wrap>
                <span>
                  {`${agent.hostname}：仓库 ${status.remote ?? '-'}（${status.branch ?? '-'}@${status.head ?? '-'}）`}
                  {changes.length > 0
                    ? `，本地改动 ${changes.length} 处`
                    : ''}
                  {behind
                    ? '，远端有新提交'
                    : ''}
                </span>
                {changes.length > 0 && (
                  <Typography.Text type="secondary" style={{ fontSize: 12 }} code>
                    {changes
                      .slice(0, DRIFT_PREVIEW_LIMIT)
                      .map((c) => `${c.code} ${c.path}`)
                      .join('；')}
                    {changes.length > DRIFT_PREVIEW_LIMIT
                      ? ` 等 ${changes.length} 处`
                      : ''}
                  </Typography.Text>
                )}
                <PermGuard perm="stack:write">
                  <Button
                    size="small"
                    loading={pullMutation.isPending && pullMutation.variables?.agentId === agent.id}
                    onClick={() => pullMutation.mutate({ agentId: agent.id })}
                  >
                    拉取更新
                  </Button>
                </PermGuard>
              </Space>
            }
          />
        )
      })}

      {/* Attach repo modal: remote required, branch defaults to main (remote branch must already exist) */}
      <Modal
        title={attachAgent ? `接入 Git 仓库 — ${attachAgent.hostname}` : '接入 Git 仓库'}
        open={!!attachAgent}
        onCancel={() => setAttachAgent(null)}
        onOk={submitAttach}
        confirmLoading={pullMutation.isPending}
        okText="接入并拉取"
        cancelText="取消"
        maskClosable={false}
      >
        <Form form={form} layout="vertical">
          <Form.Item
            name="remote"
            label="仓库地址"
            rules={[{ required: true, message: '请输入仓库地址' }]}
            extra="支持 https / ssh / 本地路径；不允许 ext:: 传输助手语法"
          >
            <Input placeholder="https://git.example.com/ops/stacks.git" />
          </Form.Item>
          <Form.Item
            name="branch"
            label="分支"
            rules={[{ required: true, message: '请输入分支名' }]}
            extra="要求远端分支已存在（空仓库请先推送首版）"
          >
            <Input placeholder="main" />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  )
}

export default GitBar
