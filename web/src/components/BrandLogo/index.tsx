// Brand inline logo: content is in sync with assets/logo.svg, fill is injected via props.
// Not using <img src="logo.svg"> directly because an external SVG is a closed scope and the
// page cannot change its internal fill —— once inlined the color follows the theme preset live.
interface BrandLogoProps {
  size?: number
  color: string
}

export const BrandLogo = ({ size = 28, color }: BrandLogoProps) => (
  <svg
    viewBox="0 0 1024 1024"
    width={size}
    height={size}
    aria-hidden="true"
    focusable="false"
  >
    <path
      d="M785.203 242.842l106.496 61.44v151.244L710.298 560.23l-0.461-146.995-112.845-65.229 188.211-105.164z m-80.742-46.592L518.605 302.746 326.4 191.796 511.59 84.89 704.46 196.3zM316.416 849.92L131.584 743.168V542.72l185.088 106.189-0.256 201.011z m76.8 44.34l-0.102-201.524 120.268 68.966 119.348-68.915-0.922 200.448-120.269 69.325-118.323-68.3h-0.051z m49.05-547.84l-125.338 71.73-0.154 141.005-185.241-108.032V304.282l118.784-68.608 191.795 110.694h0.102z m449.433 196.863v199.885L711.117 847.411l-0.563-199.577 181.145-104.55zM519.68 391.168l114.176 65.894-0.717 147.661-119.808 69.223-120.32-70.247-0.051-141.619 126.822-70.912z"
      fill={color}
    />
  </svg>
)
