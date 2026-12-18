# Logos de servicios

Copiados el 30 nov 2026 de [homarr-labs/dashboard-icons](https://github.com/homarr-labs/dashboard-icons) (`svg/` y `png/`), licencia Apache 2.0. Farranest los sirve desde aquí: el navegador no pide nada fuera.

Los nombres y logos son marcas de sus dueños. Están solo para reconocer cada servicio y no implican ningún respaldo.

Antes de copiarlos se comprobó que ningún SVG trae `<script>`, `foreignObject`, enlaces externos ni manejadores `on*`. `clamav-security` no se trajo: el SVG pesaba 340 KB por una imagen incrustada y el PNG venía vacío.

El 17 dic 2026 se añadieron `tailscale`, `ntfy`, `proton-vpn`, `proton-drive` y `google-drive` con la misma comprobación (solo traen un `<style>` de clases, sin scripts ni enlaces).

Para añadir uno, copia el fichero aquí y añade su entrada en `src/lib/logos.ts`.
