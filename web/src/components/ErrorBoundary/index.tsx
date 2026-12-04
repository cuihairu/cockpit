import { Component, ErrorInfo, ReactNode } from 'react'
import { Button, Result } from 'antd'

interface Props {
	children: ReactNode
}

interface State {
	hasError: boolean
	error: Error | null
	errorInfo: ErrorInfo | null
}

/**
 * Error Boundary component
 * Catches JavaScript errors in the child tree, logs the error, and shows a fallback UI
 */
class ErrorBoundary extends Component<Props, State> {
	constructor(props: Props) {
		super(props)
		this.state = { hasError: false, error: null, errorInfo: null }
	}

	static getDerivedStateFromError(_error: Error): Partial<State> {
		// Update state so the next render shows the degraded UI
		return { hasError: true }
	}

	componentDidCatch(error: Error, errorInfo: ErrorInfo) {
		// Error logs could be reported to the server here
		console.error('Error Boundary caught an error:', error, errorInfo)
		this.setState({
			error,
			errorInfo,
		})
	}

	handleReset = () => {
		this.setState({ hasError: false, error: null, errorInfo: null })
		// Try reloading the page
		window.location.reload()
	}

	render() {
		if (this.state.hasError) {
			// A custom degraded UI could be rendered here
			return (
				<div style={{
					display: 'flex',
					justifyContent: 'center',
					alignItems: 'center',
					height: '100vh',
					padding: '24px',
				}}>
					<Result
						status="error"
						title="页面出现错误"
						subTitle="抱歉，页面遇到了一些问题。请尝试刷新页面或联系管理员。"
						extra={
							<Button type="primary" onClick={this.handleReset}>
								刷新页面
							</Button>
						}
					/>
				</div>
			)
		}

		return this.props.children
	}
}

export default ErrorBoundary
