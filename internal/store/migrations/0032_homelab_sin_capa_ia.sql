-- El mapa del homelab ya no tiene capa de IA, posiciones ni decisiones: los
-- diagramas los rehace el agente «diagramas» a partir de los hechos.
DROP TABLE IF EXISTS homelab_ai;
DROP TABLE IF EXISTS homelab_positions;
DROP TABLE IF EXISTS homelab_decisions;
DROP TABLE IF EXISTS homelab_hosts;
