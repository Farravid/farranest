package l10n

// Catalog of the outside tools: other people's MCP servers.

func init() {
	register(map[string]string{
		"its answer is too big": "su respuesta es demasiado grande",
		"it redirects to another address, and Farranest does not follow it":           "redirige a otra dirección, y Farranest no la sigue",
		"its name now points to another network: check the address and save it again": "su nombre apunta ahora a otra red: revisa la dirección y guárdala de nuevo",
		"it does not answer like an MCP server":                                       "no responde como un servidor MCP",
		"it answered with HTTP %d":                                                    "ha respondido con HTTP %d",
		"it did not answer in time":                                                   "no ha respondido a tiempo",
		"it could not be reached":                                                     "no se puede llegar a él",
		"it has more than %d tools":                                                   "tiene más de %d herramientas",
		"its saved token cannot be read: enter it again":                              "no se puede leer su token guardado: escríbelo de nuevo",

		"Do not put a user or password in the address: use the token or a header":                                                             "No pongas usuario ni contraseña en la dirección: usa el token o una cabecera",
		"The address carries a key (“%s”): put it in the token or in a header, where it is stored sealed":                                     "La dirección lleva una clave («%s»): ponla en el token o en una cabecera, donde se guarda cifrada",
		"A server outside your network needs https://: with http:// anybody on the way reads the token and the questions":                     "Un servidor de fuera de tu red necesita https://: con http:// cualquiera por el camino lee el token y las preguntas",
		"The server needs a name of up to 60 characters":                                                                                      "El servidor necesita un nombre de 60 caracteres como mucho",
		"You changed the address of the server: enter its token and headers again (Farranest does not send the saved ones to another server)": "Has cambiado la dirección del servidor: escribe otra vez su token y sus cabeceras (Farranest no envía los guardados a otro servidor)",
		"The saved token cannot be read: enter it again":                                                                                      "No se puede leer el token guardado: escríbelo de nuevo",
		"The token or the headers are not valid":                                                                                              "El token o las cabeceras no son válidos",
		"The header “%s” is not valid":                                                                                                        "La cabecera «%s» no es válida",
		"There are already %d servers: delete one first":                                                                                      "Ya hay %d servidores: borra uno antes",
		"That tool cannot be used":                                                                                                            "Esa herramienta no se puede usar",
		"That agent cannot use this tool: one that changes something is only for the assistant, with a person in front":                       "Ese agente no puede usar esta herramienta: una que cambia algo es solo para el asistente, con una persona delante",
		"The server changed this tool while you were looking at it: read it again":                                                            "El servidor ha cambiado esta herramienta mientras la mirabas: léela de nuevo",
		"No outside server has that id, or it has no such tool":                                                                               "Ningún servidor externo tiene ese id, o no tiene esa herramienta",

		"Outside tools: “%s”":                        "Herramientas externas: «%s»",
		"New outside server “%s” (%s)":               "Servidor externo nuevo: «%s» (%s)",
		"Outside server “%s” changed (%s)":           "Servidor externo «%s» cambiado (%s)",
		"Outside server “%s” deleted":                "Servidor externo «%s» borrado",
		"Outside tool “%s” of “%s” turned off":       "Herramienta externa «%s» de «%s» apagada",
		"Outside tool “%s” of “%s” approved for: %s": "Herramienta externa «%s» de «%s» aprobada para: %s",

		"Nothing was sent: %s": "No se ha enviado nada: %s",
		"The outside server “%s” is not there: %s. Go on without it.":                                                                     "El servidor externo «%s» no está: %s. Sigue sin él.",
		"The outside server “%s” received the question and gave no answer: %s. Go on without it.":                                         "El servidor externo «%s» ha recibido la pregunta y no ha respondido: %s. Sigue sin él.",
		"That outside tool is not available: it is off, or its server changed it and a person has to look at it.":                         "Esa herramienta externa no está disponible: está apagada, o su servidor la ha cambiado y una persona tiene que mirarla.",
		"An outside tool that changes something needs a person to confirm it.":                                                            "Una herramienta externa que cambia algo necesita que una persona lo confirme.",
		"Its server changed this tool since a person approved it, so it is off until they look at it in Settings › AI. Nothing was sent.": "Su servidor ha cambiado esta herramienta desde que una persona la aprobó, así que está apagada hasta que la mire en Ajustes › IA. No se ha enviado nada.",

		"The search brought nothing back.": "La búsqueda no ha devuelto nada.",
		"The database reached its connection limit (max_connections). The two results agree: lower the number of Immich workers first, and raise the limit only if that is not enough.": "La base de datos ha llegado a su límite de conexiones (max_connections). Los dos resultados coinciden: baja primero el número de procesos de Immich y sube el límite solo si no basta.",
		"I read this on the web, so before changing anything I would ask you.":             "Esto lo he leído en la web, así que antes de cambiar nada te preguntaría.",
		"I have no tool to search the web. An administrator can add one in Settings › AI.": "No tengo ninguna herramienta para buscar en la web. Un administrador puede añadir una en Ajustes › IA.",
		"Searching the web…": "Buscando en la web…",
	})
}
