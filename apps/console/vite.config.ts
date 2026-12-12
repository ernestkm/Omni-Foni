import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The console talks to the identity and reports facades through paths that the
// production reverse proxy also owns, so the app never needs CORS.
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      "/api/identity": {
        target: process.env.IDENTITY_ORIGIN ?? "http://localhost:50056",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/identity/, ""),
      },
      "/api/reports": {
        target: process.env.REPORTS_ORIGIN ?? "http://localhost:50062",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/reports/, ""),
      },
      "/api/catalogue": {
        target: process.env.CATALOGUE_ORIGIN ?? "http://localhost:50065",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/catalogue/, ""),
      },
      "/api/routing": {
        target: process.env.ROUTING_ORIGIN ?? "http://localhost:50066",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/routing/, ""),
      },
      "/api/sbc": {
        target: process.env.SBC_ORIGIN ?? "http://localhost:50067",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/sbc/, ""),
      },
      "/api/compliance": {
        target: process.env.COMPLIANCE_ORIGIN ?? "http://localhost:50068",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/compliance/, ""),
      },
      "/api/charging": {
        target: process.env.CHARGING_ORIGIN ?? "http://localhost:50073",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/charging/, ""),
      },
      "/api/mnogateway": {
        target: process.env.MNOGATEWAY_ORIGIN ?? "http://localhost:50074",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/mnogateway/, ""),
      },
      "/api/payments-admin": {
        target: process.env.PAYMENTS_ADMIN_ORIGIN ?? "http://localhost:50069",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/payments-admin/, ""),
      },
      "/api/billing": {
        target: process.env.BILLING_ORIGIN ?? "http://localhost:50075",
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/api\/billing/, ""),
      },
    },
  },
  build: {
    sourcemap: false,
    target: "es2022",
  },
});
