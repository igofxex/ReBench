import { PHASE_DEVELOPMENT_SERVER } from "next/constants.js";

/** @type {(phase: string) => import('next').NextConfig} */
const nextConfig = (phase) => {
  const isDev = phase === PHASE_DEVELOPMENT_SERVER;

  if (isDev) {
    const backend = process.env.REBENCH_API ?? "http://127.0.0.1:8787";
    return {
      async rewrites() {
        return [
          {
            source: "/api/:path*",
            destination: `${backend}/api/:path*`,
          },
        ];
      },
    };
  }

  return {
    output: "export",
    images: { unoptimized: true },
    trailingSlash: true,
  };
};

export default nextConfig;
