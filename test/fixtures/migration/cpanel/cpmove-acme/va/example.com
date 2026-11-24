billing@example.com: accounts@outside.example, jo@example.com
billing@example.com: jo@example.com
pipe@example.com: "|/home/acme/bin/handler.php"
sales@example.com: sales@example.com,"|/usr/local/cpanel/bin/autorespond sales@example.com /home/acme/.autorespond"
owner@example.com: acme
*: jo@example.com
