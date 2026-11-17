-- MariaDB dump 10.19  Distrib 10.4.31-MariaDB, for Linux (x86_64)
--
-- Host: localhost    Database: acme_wp

CREATE TABLE `wp_posts` (
  `id` int(11) NOT NULL AUTO_INCREMENT,
  `title` varchar(200) NOT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT INTO `wp_posts` VALUES (1,'Hello');
