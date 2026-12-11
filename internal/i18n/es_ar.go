package i18n

// Rioplatense Spanish, with voseo: only what differs from neutral Spanish.
var spanishAR = catalog{
	name:     "Español (rioplatense)",
	parent:   Spanish,
	weekdays: spanish.weekdays,
	months:   spanish.months,
	messages: map[string]string{
		"○ sync stopped · run wa sync": "○ sync detenido · ejecutá wa sync",
		"Leave %[1]s? %[2]s leave · %[3]s leave and delete the local copy · N cancel · everyone will see you left":                               "¿Salir %[1]s? %[2]s salir · %[3]s salir y borrar la copia local · N cancelar · todos van a ver que saliste",
		"WhatsApp no longer keeps %s and the phone did not answer; try again with the phone online":                                              "WhatsApp ya no guarda %s y el teléfono no respondió; probá de nuevo con el teléfono conectado",
		"WhatsApp no longer keeps %s and the phone's re-upload arrives unreadable (a WhatsApp fault since late September); open it on the phone": "WhatsApp ya no guarda %s y el reenvío del teléfono llega ilegible (falla de WhatsApp desde fines de septiembre); abrilo en el teléfono",
		"Write a message…":                 "Escribí un mensaje…",
		"could not download the audio: %v": "no se pudo bajar el audio: %v",
		"could not download: %v":           "no se pudo bajar: %v",
		"could not find a display to show pictures on (%s); set WA_MPV_ARGS": "no encuentro una pantalla para mostrar imágenes (%s); configurá WA_MPV_ARGS",
		"deleted for you: %d":          "eliminados para vos: %d",
		"no player found: install mpv": "no hay reproductor: instalá mpv",
		"outcome unknown: wacli did not answer in time; check the history before resending": "resultado incierto: wacli no respondió a tiempo; revisá el historial antes de reenviar",
		"wa: the terminal is too small": "wa: la terminal es demasiado chica",
		"wait: %s":                      "esperá: %s",
		"you":                           "vos",
		"yourself (your own chat)":      "vos mismo (tu propio chat)",
		"⏳ downloading the %s from %s… · esc cancels":  "⏳ bajando %s de %s… · esc cancela",
		"⏳ downloading the audio from %s… · p cancels": "⏳ bajando el audio de %s… · p cancela",
	},
}
