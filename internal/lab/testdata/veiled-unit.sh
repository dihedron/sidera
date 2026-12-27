if [ ! -f /usr/lib/systemd/system/veiled.service ]; then
	mkdir -p /usr/lib/systemd/system
	printf '[Service]\nExecStart=/bin/sleep 9999\n[Install]\nWantedBy=multi-user.target\n' >/usr/lib/systemd/system/veiled.service
	systemctl daemon-reload && systemctl enable --now veiled
fi
