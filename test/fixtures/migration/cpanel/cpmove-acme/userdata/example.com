---
customlog:
  - format: combined
    target: /etc/apache2/logs/domlogs/example.com
documentroot: /home/acme/public_html
group: acme
hascgi: 1
homedir: /home/acme
ip: 192.0.2.10
owner: root
phpopenbasedirprotect: 1
phpversion: ea-php81
port: 80
serveradmin: webmaster@example.com
serveralias: www.example.com mail.example.com example.org www.example.org
servername: example.com
usecanonicalname: 'Off'
user: acme
