package l10n

// Spanish catalog of the monthly report.
func init() {
	register(map[string]string{
		"Monthly report, January %d":                     "Informe mensual, enero de %d",
		"Monthly report, February %d":                    "Informe mensual, febrero de %d",
		"Monthly report, March %d":                       "Informe mensual, marzo de %d",
		"Monthly report, April %d":                       "Informe mensual, abril de %d",
		"Monthly report, May %d":                         "Informe mensual, mayo de %d",
		"Monthly report, June %d":                        "Informe mensual, junio de %d",
		"Monthly report, July %d":                        "Informe mensual, julio de %d",
		"Monthly report, August %d":                      "Informe mensual, agosto de %d",
		"Monthly report, September %d":                   "Informe mensual, septiembre de %d",
		"Monthly report, October %d":                     "Informe mensual, octubre de %d",
		"Monthly report, November %d":                    "Informe mensual, noviembre de %d",
		"Monthly report, December %d":                    "Informe mensual, diciembre de %d",
		"Average availability: %s (monitors: %d)":        "Disponibilidad media: %s (monitores: %d)",
		"Without failures: %d":                           "Sin fallos: %d",
		"Without data: %d":                               "Sin datos: %d",
		"Data for %d of %d days":                         "Datos de %d de %d días",
		"There is no availability data for this month.":  "No hay datos de disponibilidad de este mes.",
		"No outages":                                     "Sin caídas",
		"Outages: %d, %s in total":                       "Caídas: %d, %s en total",
		"%s on day %d, %s":                               "%s el día %d, %s",
		"%s, since before this month":                    "%s, desde antes de este mes",
		"%s, still down":                                 "%s, sigue caído",
		"No backups are watched":                         "No hay copias vigiladas",
		"Backups today: %d of %d fine":                   "Copias hoy: %d de %d bien",
		"not working":                                    "no funciona",
		"not watched":                                    "sin vigilar",
		"the machine is not reporting":                   "la máquina no informa",
		"state unknown":                                  "estado desconocido",
		"%s, last good copy %s":                          "%s, última copia buena %s",
		"%s, no good copy yet":                           "%s, sin ninguna copia buena",
		"The report could not be made; the log says why": "No se pudo hacer el informe; el registro dice por qué",
	})
}
